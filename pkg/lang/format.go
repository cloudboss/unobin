package lang

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// FormatOptions configures Format behavior. The zero value means
// "use defaults": MaxColumn is taken to be DefaultMaxColumn, and
// WrapStrings is false.
type FormatOptions struct {
	// MaxColumn is the soft target line width. The formatter prefers
	// to break long lines so no rendered line exceeds this width. Some
	// constructs (a literal-mode triple-quoted string, or a single
	// token that won't fit anywhere) can still go past this width.
	MaxColumn int

	// WrapStrings, when true, lets the formatter rewrite an overflowing
	// single-quoted string as a folded (>-) or joined (\-) triple-quoted
	// string so the body wraps within the line budget. When false, a
	// single-quoted string keeps its form even when it overflows.
	WrapStrings bool
}

// DefaultMaxColumn is the line width used when FormatOptions.MaxColumn
// is unset.
const DefaultMaxColumn = 100

// Format renders a parsed File back to canonical UB source using the
// default options. Comments captured during parsing are interleaved
// at their original positions; non-comment whitespace is normalized.
// Output is stable: re-parsing the result and feeding it back through
// Format yields the same bytes.
func Format(file *File) ([]byte, error) {
	return FormatWith(file, FormatOptions{})
}

// FormatExpr renders one expression without a field key or trailing newline.
func FormatExpr(expr Expr) (string, error) {
	w := formatter{maxColumn: DefaultMaxColumn, canonicalExpr: true}
	if err := w.writeExpr(expr, ""); err != nil {
		return "", err
	}
	return w.buf.String(), nil
}

// FormatTypeExpr renders one type expression without a field key or trailing newline.
func FormatTypeExpr(expr TypeExpr) (string, error) {
	w := formatter{maxColumn: DefaultMaxColumn, canonicalExpr: true}
	if err := w.writeTypeExpr(expr, ""); err != nil {
		return "", err
	}
	return w.buf.String(), nil
}

// FormatWith renders a parsed File with the supplied options. Zero
// values fall back to their package defaults.
func FormatWith(file *File, opts FormatOptions) ([]byte, error) {
	maxColumn := opts.MaxColumn
	if maxColumn <= 0 {
		maxColumn = DefaultMaxColumn
	}
	var source []byte
	if file.Body != nil {
		source = file.Body.Source
	}
	w := &formatter{
		comments:    file.Comments,
		maxColumn:   maxColumn,
		source:      source,
		wrapStrings: opts.WrapStrings,
	}
	if err := w.writeFile(file); err != nil {
		return nil, err
	}
	return []byte(w.buf.String()), nil
}

type formatter struct {
	buf           strings.Builder
	comments      []Comment
	cIdx          int
	lastLine      int
	maxColumn     int
	source        []byte
	wrapStrings   bool
	canonicalExpr bool
}

const fmtStep = "  "

func (w *formatter) writeFile(file *File) error {
	if file.Body == nil {
		return nil
	}
	if err := w.writeFields(file.Body.Fields, "", len(w.source)); err != nil {
		return err
	}
	w.flushBefore(math.MaxInt, "")
	return nil
}

// writeFields emits a list of object fields, applying value-column
// alignment within each group of consecutive single-line fields. A
// blank line in the source or a multi-line field breaks a group;
// intervening line comments do not.
func (w *formatter) writeFields(fields []*Field, indent string, endOffset int) error {
	i := 0
	for i < len(fields) {
		end, keyCol := w.findAlignmentGroup(fields, i, indent)
		for k := i; k < end; k++ {
			field := fields[k]
			w.flushBefore(field.S.Start.Offset, indent)
			w.maybeBlankLine(field.S.Start.Line)
			if err := w.writeField(field, indent, keyCol); err != nil {
				return err
			}
			nextOffset := endOffset
			if k+1 < len(fields) {
				nextOffset = fields[k+1].S.Start.Offset
			}
			w.lastLine = w.fieldSourceEndLine(field, nextOffset)
			w.flushTrailingOnLine(w.lastLine)
			w.buf.WriteByte('\n')
		}
		i = end
	}
	return nil
}

// fieldSourceEndLine finds the final source line occupied by a field's
// value. Expression spans omit grouping parentheses, so nextOffset
// provides the upper bound (either the next field or the enclosing
// delimiter).
func (w *formatter) fieldSourceEndLine(field *Field, nextOffset int) int {
	if field.Decl != nil || field.Value == nil {
		return fieldEndLine(field)
	}
	return w.exprSourceEndLine(field.Value, nextOffset)
}

// exprSourceStart returns the offset and line of the first source byte
// of e, walking back past any leading grouping parentheses within
// [minOffset, e.Span().Start.Offset).
func (w *formatter) exprSourceStart(e Expr, minOffset int) (int, int) {
	if e == nil {
		return 0, 0
	}
	start := e.Span().Start
	if len(w.source) == 0 || start.Offset <= minOffset || start.Offset > len(w.source) {
		return start.Offset, start.Line
	}
	if minOffset < 0 {
		minOffset = 0
	}
	firstOffset := start.Offset
	for offset := start.Offset - 1; offset >= minOffset; offset-- {
		if commentStart, ok := w.sourceCommentStart(offset, minOffset, start.Offset); ok {
			offset = commentStart
			continue
		}
		switch w.source[offset] {
		case ' ', '\t', '\r', '\n':
			continue
		case '(':
			firstOffset = offset
			continue
		}
		break
	}
	if firstOffset == start.Offset {
		return start.Offset, start.Line
	}
	line := start.Line
	for _, b := range w.source[firstOffset:start.Offset] {
		if b == '\n' {
			line--
		}
	}
	return firstOffset, line
}

// exprSourceEndLine finds the final source line occupied by e before
// nextOffset, including closing grouping parentheses and compound
// suffixes whose AST spans omit an end position.
func (w *formatter) exprSourceEndLine(e Expr, nextOffset int) int {
	if e == nil || len(w.source) == 0 {
		return valueEndLine(e)
	}
	start := e.Span().Start
	if start.Offset < 0 || nextOffset <= start.Offset || nextOffset > len(w.source) {
		return valueEndLine(e)
	}
	for offset := nextOffset - 1; offset >= start.Offset; offset-- {
		if commentStart, ok := w.sourceCommentStart(offset, start.Offset, nextOffset); ok {
			offset = commentStart
			continue
		}
		switch w.source[offset] {
		case ' ', '\t', '\r', '\n':
			continue
		}
		line := start.Line
		for _, b := range w.source[start.Offset:offset] {
			if b == '\n' {
				line++
			}
		}
		return line
	}
	return valueEndLine(e)
}

func (w *formatter) sourceCommentStart(offset, minOffset, maxOffset int) (int, bool) {
	if len(w.comments) == 0 {
		return 0, false
	}
	// Find the first comment with Start.Offset > offset; only its immediate
	// predecessor can contain offset because comments are sorted and disjoint.
	idx, _ := slices.BinarySearchFunc(w.comments, offset+1, func(c Comment, target int) int {
		return cmp.Compare(c.S.Start.Offset, target)
	})
	if idx == 0 {
		return 0, false
	}
	comment := w.comments[idx-1]
	start := comment.S.Start.Offset
	if start < minOffset || start >= maxOffset {
		return 0, false
	}
	if offset >= start && offset < start+len(comment.Text) {
		return start, true
	}
	return 0, false
}

// findAlignmentGroup returns the half-open range [start, end) of
// fields that form an alignment group together with the max rendered
// key length to pad each member to. A group extends while each next
// field is single-line, shares no blank line with its predecessor,
// and every member's value still fits inline at the new shared
// column.
func (w *formatter) findAlignmentGroup(fields []*Field, start int, indent string) (int, int) {
	maxKey := keyWidth(fields[start].Key)
	if !w.isSingleLineField(fields[start]) {
		return start + 1, maxKey
	}
	maxValWidth, alwaysFits, neverFits := w.alignmentValueWidth(fields[start].Value)
	if neverFits || (!alwaysFits && len(indent)+maxKey+2+maxValWidth > w.maxColumn) {
		return start + 1, maxKey
	}
	if alwaysFits {
		maxValWidth = -1
	}
	end := start + 1
	for end < len(fields) {
		if !w.isSingleLineField(fields[end]) {
			break
		}
		if w.hasBlankLineBetween(fields[end-1], fields[end]) {
			break
		}
		newMaxKey := max(maxKey, keyWidth(fields[end].Key))
		valWidth, always, never := w.alignmentValueWidth(fields[end].Value)
		if never {
			break
		}
		candMaxVal := maxValWidth
		if !always && valWidth > candMaxVal {
			candMaxVal = valWidth
		}
		if candMaxVal >= 0 && len(indent)+newMaxKey+2+candMaxVal > w.maxColumn {
			break
		}
		maxKey = newMaxKey
		maxValWidth = candMaxVal
		end++
	}
	return end, maxKey
}

func (w *formatter) alignmentValueWidth(e Expr) (width int, alwaysFits, neverFits bool) {
	switch x := e.(type) {
	case *ObjectLit, *ArrayLit, *Call, *Infix, *Prefix, *DotPath, *Conditional, *Comprehension:
		width = w.singleLineWidth(e)
		if width < 0 {
			return 0, false, true
		}
		return width, false, false
	case *StringLit:
		if w.wrapStrings && x.Form == StringSingleQuoted && canWrapStringValue(x.Value) {
			return stringInlineWidth(x), false, false
		}
	case *InterpolatedString:
		if w.wrapStrings && x.Form == StringSingleQuoted && w.canWrapInterpolated(x) {
			width = w.interpolatedInlineWidth(x)
			if width < 0 {
				return 0, true, false
			}
			return width, false, false
		}
	}
	return 0, true, false
}

// hasBlankLineBetween reports whether the source has at least one
// blank line between prev and next. The walk considers comments that
// fall between the two fields so a run of comment-only lines does not
// look like a blank.
func (w *formatter) hasBlankLineBetween(prev, next *Field) bool {
	if w.canonicalExpr {
		return false
	}
	nextOff := next.S.Start.Offset
	cursorLine := w.fieldSourceEndLine(prev, nextOff)
	for k := w.cIdx; k < len(w.comments); k++ {
		c := w.comments[k]
		if c.S.Start.Offset <= prev.S.Start.Offset {
			continue
		}
		if c.S.Start.Offset >= nextOff {
			break
		}
		if c.S.Start.Line-cursorLine > 1 {
			return true
		}
		cursorLine = c.S.Start.Line
	}
	return next.S.Start.Line-cursorLine > 1
}

// writeField emits one field, padding the key column so the value
// starts at the same column as every other field in the group.
func (w *formatter) writeField(field *Field, indent string, keyCol int) error {
	if field.Decl != nil {
		return w.writeSelectorField(field, indent)
	}
	w.buf.WriteString(indent)
	rendered := renderFieldKey(field.Key)
	w.buf.WriteString(rendered)
	w.buf.WriteByte(':')
	for n := keyCol - len(rendered) + 1; n > 0; n-- {
		w.buf.WriteByte(' ')
	}
	return w.writeExpr(field.Value, indent)
}

func (w *formatter) writeSelectorField(field *Field, indent string) error {
	w.buf.WriteString(indent)
	if !field.Decl.Default {
		w.buf.WriteString(renderFieldKey(field.Key))
		w.buf.WriteString(": ")
	}
	w.buf.WriteString(renderSelector(field.Decl.Selector))
	w.buf.WriteByte(' ')
	return w.writeSelectorBody(field.Decl.Body, indent)
}

// column returns the column of the next character to be written,
// counted from the start of the current line.
func (w *formatter) column() int {
	s := w.buf.String()
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		return len(s) - i - 1
	}
	return len(s)
}

// isSingleLineField reports whether a field's value renders on a
// single line. Empty collections count as single-line; objects,
// arrays, and calls with a renderable inline form also count (the
// renderer decides at write time whether the column budget allows it).
// Multi-line strings, calls with a forced-multi-line argument, and
// non-empty type-object literals always expand onto multiple lines.
func (w *formatter) isSingleLineField(field *Field) bool {
	if field.Decl != nil {
		return false
	}
	return w.singleLineWidth(field.Value) >= 0
}

func keyWidth(k FieldKey) int {
	return len(renderFieldKey(k))
}

// renderFieldKey renders a field key as its source text. Dotted path
// keys join their segments, string keys stay single-quoted so data
// keys such as '@type' never turn into meta keys, and identifier keys
// defer to RenderKey.
func renderFieldKey(k FieldKey) string {
	switch k.Kind {
	case FieldPath:
		return strings.Join(k.Path, ".")
	case FieldString:
		return renderString(k.String)
	default:
		return RenderKey(k.Name)
	}
}

func renderSelector(sel Selector) string {
	parts := make([]string, 0, len(sel.Parts))
	for _, part := range sel.Parts {
		parts = append(parts, part.Name)
	}
	return strings.Join(parts, ".")
}

// singleLineWidth returns the rendered width of e if it can be emitted
// on a single line, or -1 if the subtree forces a multi-line form. The
// multi-line forcers are: a multi-line triple-quoted string anywhere in
// the subtree, a comment whose source offset falls inside the span of any
// enclosing collection, and a non-empty type-object literal.
func (w *formatter) singleLineWidth(e Expr) int {
	switch x := e.(type) {
	case *StringLit:
		if isMultilineStringLit(x) {
			return -1
		}
		return stringInlineWidth(x)
	case *InterpolatedString:
		return w.interpolatedInlineWidth(x)
	case *NumberLit:
		return len(x.Value)
	case *BoolLit:
		if x.Value {
			return len("true")
		}
		return len("false")
	case *NullLit:
		return len("null")
	case *Ident:
		return len(x.Name)
	case *ObjectLit:
		return w.objectInlineWidth(x)
	case *ArrayLit:
		return w.arrayInlineWidth(x)
	case *DotPath:
		return w.dotPathWidth(x)
	case *Call:
		return w.callInlineWidth(x)
	case *Infix:
		prec := opPrec(x.Op)
		l := w.parenWidth(x.Left, operandParens(x.Left, prec, false))
		if l < 0 {
			return -1
		}
		r := w.parenWidth(x.Right, operandParens(x.Right, prec, true))
		if r < 0 {
			return -1
		}
		return l + 1 + len(x.Op) + 1 + r
	case *Prefix:
		i := w.parenWidth(x.Expr, prefixParens(x.Expr))
		if i < 0 {
			return -1
		}
		return len(x.Op) + i
	case *Conditional:
		return w.conditionalInlineWidth(x)
	case *Comprehension:
		return w.comprehensionInlineWidth(x)
	case TypeExpr:
		return w.typeExprWidth(x)
	case nil:
		return len("null")
	}
	return -1
}

// parenWidth measures e with the parens its position adds, or -1
// when e forces a multi-line form.
func (w *formatter) parenWidth(e Expr, parens bool) int {
	width := w.singleLineWidth(e)
	if width < 0 || !parens {
		return width
	}
	return width + 2
}

// conditionalInlineWidth returns the single-line width of `if cond then
// a else b`, or -1 when any part forces a multi-line form.
func (w *formatter) conditionalInlineWidth(c *Conditional) int {
	cw := w.parenWidth(c.Cond, exprLevelParens(c.Cond))
	if cw < 0 {
		return -1
	}
	tw := w.singleLineWidth(c.Then)
	if tw < 0 {
		return -1
	}
	ew := w.singleLineWidth(c.Else)
	if ew < 0 {
		return -1
	}
	return len("if ") + cw + len(" then ") + tw + len(" else ") + ew
}

// comprehensionInlineWidth returns the single-line width of a list or
// map comprehension, or -1 when any part forces a multi-line form.
func (w *formatter) comprehensionInlineWidth(c *Comprehension) int {
	if w.hasCommentInSpan(c.S.Start.Offset, c.S.End.Offset) {
		return -1
	}
	srcW := w.parenWidth(c.Source, exprLevelParens(c.Source))
	if srcW < 0 {
		return -1
	}
	valW := w.singleLineWidth(c.Value)
	if valW < 0 {
		return -1
	}
	// open + " for " + names + " in " + source + " : "
	total := 1 + len(" for ") + len(strings.Join(c.Names, ", ")) + len(" in ") + srcW + len(" : ")
	if c.Kind == CompMap {
		keyW := w.parenWidth(c.Key, exprLevelParens(c.Key))
		if keyW < 0 {
			return -1
		}
		total += keyW + len(" => ")
	}
	total += valW
	if c.Group {
		total += len("...")
	}
	if c.Filter != nil {
		fw := w.parenWidth(c.Filter, exprLevelParens(c.Filter))
		if fw < 0 {
			return -1
		}
		total += len(" when ") + fw
	}
	return total + len(" ") + 1 // trailing space + close delimiter
}

// fitsOnLine reports whether e's single-line form fits between column
// and the formatter's max column.
func (w *formatter) fitsOnLine(e Expr, column int) bool {
	width := w.singleLineWidth(e)
	if width < 0 {
		return false
	}
	return column+width <= w.maxColumn
}

func stringInlineWidth(s *StringLit) int {
	if s.Form == StringTripleQuoteSingleLine && canTripleQuoteSingleLine(s.Value) {
		return 6 + len(s.Value)
	}
	return len(renderString(s.Value))
}

// authorExpandedObject reports whether the source placed the first field
// on a line below the opening brace. The formatter keeps such an object
// multi-line even when it would fit, so the layout an author chose for a
// block survives a reformat.
func authorExpandedObject(o *ObjectLit) bool {
	return len(o.Fields) > 0 && o.Fields[0].S.Start.Line > o.S.Start.Line
}

// authorExpandedArray is the array counterpart of authorExpandedObject:
// an array whose first element starts below the opening bracket stays
// multi-line, which keeps record-style lists one entry per line.
func (w *formatter) authorExpandedArray(a *ArrayLit) bool {
	if len(a.Elements) == 0 {
		return false
	}
	startLine := a.Elements[0].Span().Start.Line
	if minOffset, ok := w.arrayElemsStartOffset(a); ok {
		_, startLine = w.exprSourceStart(a.Elements[0], minOffset)
	}
	return startLine > a.S.Start.Line
}

func (w *formatter) objectInlineWidth(o *ObjectLit) int {
	if w.hasCommentInSpan(o.S.Start.Offset, o.S.End.Offset) {
		return -1
	}
	if !w.canonicalExpr && authorExpandedObject(o) {
		return -1
	}
	if len(o.Fields) == 0 {
		return 2
	}
	total := 4
	for i, f := range o.Fields {
		if f.Decl != nil {
			return -1
		}
		vw := w.singleLineWidth(f.Value)
		if vw < 0 {
			return -1
		}
		total += keyWidth(f.Key) + 2 + vw
		if i > 0 {
			total += 2
		}
	}
	return total
}

func (w *formatter) arrayInlineWidth(a *ArrayLit) int {
	if w.hasCommentInSpan(a.S.Start.Offset, a.S.End.Offset) {
		return -1
	}
	if !w.canonicalExpr && w.authorExpandedArray(a) {
		return -1
	}
	if len(a.Elements) == 0 {
		return 2
	}
	total := 2
	for i, el := range a.Elements {
		ew := w.singleLineWidth(el)
		if ew < 0 {
			return -1
		}
		total += ew
		if i > 0 {
			total += 2
		}
	}
	return total
}

func (w *formatter) dotPathWidth(dp *DotPath) int {
	total := 0
	if dp.Root != nil {
		total += len(dp.Root.Name)
	}
	for _, seg := range dp.Segments {
		if seg.Splat {
			total += 3
			continue
		}
		if seg.Index != nil {
			iw := w.singleLineWidth(seg.Index)
			if iw < 0 {
				return -1
			}
			total += 2 + iw
			continue
		}
		if seg.Guarded {
			total++
		}
		total += 1 + len(seg.Name)
	}
	return total
}

func (w *formatter) callInlineWidth(c *Call) int {
	if w.hasCommentInSpan(c.S.Start.Offset, c.S.End.Offset) {
		return -1
	}
	total := 2
	switch {
	case c.Library != nil && c.Func != nil:
		total += len(c.Library.Name) + 1 + len(c.Func.Name)
	case c.Callee != nil:
		total += len(c.Callee.Name)
	}
	for i, a := range c.Args {
		aw := w.singleLineWidth(a)
		if aw < 0 {
			return -1
		}
		total += aw
		if i > 0 {
			total += 2
		}
	}
	return total
}

func (w *formatter) typeExprWidth(t TypeExpr) int {
	switch x := t.(type) {
	case *TypeAtomic:
		return len(x.Name)
	case *TypeList:
		i := w.typeExprWidth(x.Elem)
		if i < 0 {
			return -1
		}
		return len("list(") + i + 1
	case *TypeMap:
		i := w.typeExprWidth(x.Elem)
		if i < 0 {
			return -1
		}
		return len("map(") + i + 1
	case *TypeObject:
		if len(x.Fields) == 0 && !w.hasCommentInSpan(x.S.Start.Offset, x.S.End.Offset) {
			if x.Open {
				return len("open(object({}))")
			}
			return len("object({})")
		}
		return -1
	case *TypeTuple:
		total := len("tuple()")
		for i, el := range x.Elements {
			ew := w.typeExprWidth(el)
			if ew < 0 {
				return -1
			}
			total += ew
			if i > 0 {
				total += 2
			}
		}
		return total
	case *TypeOptional:
		i := w.typeExprWidth(x.Elem)
		if i < 0 {
			return -1
		}
		return len("optional(") + i + 1
	case *TypeLibraryConfig:
		if x.Path == nil {
			return len("library-config('')")
		}
		return len("library-config(") + stringInlineWidth(x.Path) + 1
	}
	return -1
}

// hasCommentInSpan reports whether any not-yet-flushed comment's source
// offset falls within [start, end).
func (w *formatter) hasCommentInSpan(start, end int) bool {
	for k := w.cIdx; k < len(w.comments); k++ {
		off := w.comments[k].S.Start.Offset
		if off >= end {
			return false
		}
		if off >= start {
			return true
		}
	}
	return false
}

func (w *formatter) writeExpr(expr Expr, indent string) error {
	switch x := expr.(type) {
	case *StringLit:
		return w.writeString(x, indent)
	case *InterpolatedString:
		return w.writeInterpolated(x, indent)
	case *NumberLit:
		w.buf.WriteString(x.Value)
	case *BoolLit:
		if x.Value {
			w.buf.WriteString("true")
		} else {
			w.buf.WriteString("false")
		}
	case *NullLit:
		w.buf.WriteString("null")
	case *Ident:
		w.buf.WriteString(x.Name)
	case *ObjectLit:
		return w.writeObject(x, indent)
	case *ArrayLit:
		return w.writeArray(x, indent)
	case *DotPath:
		return w.writeDotPath(x, indent)
	case *Call:
		return w.writeCall(x, indent)
	case *Infix:
		return w.writeInfix(x, indent)
	case *Prefix:
		return w.writePrefix(x, indent)
	case *Conditional:
		return w.writeConditional(x, indent)
	case *Comprehension:
		return w.writeComprehension(x, indent)
	case TypeExpr:
		return w.writeTypeExpr(x, indent)
	case nil:
		w.buf.WriteString("null")
	default:
		return fmt.Errorf("format: unsupported expression %T", expr)
	}
	return nil
}

// writeInterpolated renders an interpolated string in its own form. A
// single-quoted or single-line triple-quoted value renders inline (a slot
// is `{{ expr }}`, with `:verb` when it carries a printf directive). A
// multi-line form re-emits the triple-quote layout. With WrapStrings, an
// overflowing single-quoted value is rewritten as a folded or joined
// triple-quote.
func (w *formatter) writeInterpolated(s *InterpolatedString, indent string) error {
	if isMultilineInterpolated(s) {
		return w.writeInterpolatedMultiline(s, s.Form, indent)
	}
	if s.Form == StringSingleQuoted && w.wrapStrings && w.shouldWrapInterpolated(s) {
		form := StringJoinedStrip
		if w.interpolatedHasSpace(s) {
			form = StringFoldedStrip
		}
		return w.writeInterpolatedMultiline(s, form, indent)
	}
	opener, closer, esc := "$'", "'", escapeInterpolatedLiteral
	if s.Form == StringTripleQuoteSingleLine {
		opener, closer, esc = "$'''", "'''", escapeTripleInterpolatedLiteral
	}
	w.buf.WriteString(opener)
	for _, part := range s.Parts {
		if part.Expr == nil {
			w.buf.WriteString(esc(part.Lit))
			continue
		}
		src, err := w.slotSource(part)
		if err != nil {
			return err
		}
		w.buf.WriteString(src)
	}
	w.buf.WriteString(closer)
	return nil
}

// writeInterpolatedMultiline emits an interpolated string in a multi-line
// triple-quote form. Each slot is rendered to its source and stood in for
// by a width-matched, spaceless sentinel so the existing fold/join wrap
// measures and breaks correctly; the real slot source is spliced back in
// afterward, never split across a line.
func (w *formatter) writeInterpolatedMultiline(
	s *InterpolatedString, form StringForm, indent string,
) error {
	var slotSrc []string
	var val strings.Builder
	for _, part := range s.Parts {
		if part.Expr == nil {
			val.WriteString(escapeTripleInterpolatedLiteral(part.Lit))
			continue
		}
		src, err := w.slotSource(part)
		if err != nil {
			return err
		}
		val.WriteString(paddedSentinel(len(slotSrc), len(src)))
		slotSrc = append(slotSrc, src)
	}
	tmp := &formatter{maxColumn: w.maxColumn, wrapStrings: w.wrapStrings}
	syn := &StringLit{Value: val.String(), Form: form}
	if err := tmp.writeMultilineString(syn, indent); err != nil {
		return err
	}
	w.buf.WriteByte('$')
	w.buf.WriteString(substituteSentinels(tmp.buf.String(), slotSrc))
	return nil
}

// slotSource renders a slot to its single-line `{{ expr }}` source
// form, with a `:verb` suffix when the slot has a printf directive.
// Slots must remain on one line so the output re-parses cleanly.
func (w *formatter) slotSource(part InterpolatedPart) (string, error) {
	tmp := &formatter{maxColumn: math.MaxInt, wrapStrings: false, canonicalExpr: true}
	tmp.buf.WriteString("{{ ")
	if err := tmp.writeExpr(part.Expr, ""); err != nil {
		return "", err
	}
	if part.Verb != "" {
		tmp.buf.WriteByte(':')
		tmp.buf.WriteString(part.Verb)
	}
	tmp.buf.WriteString(" }}")
	return tmp.buf.String(), nil
}

func (w *formatter) canWrapInterpolated(s *InterpolatedString) bool {
	for i, part := range s.Parts {
		if part.Expr != nil {
			continue
		}
		if strings.Contains(part.Lit, "'''") ||
			strings.Contains(part.Lit, `\}}`) ||
			strings.Contains(part.Lit, "  ") ||
			strings.ContainsAny(part.Lit, "\n\r\t\x00\x01") {
			return false
		}
		if i == 0 && strings.HasPrefix(part.Lit, " ") {
			return false
		}
		if i == len(s.Parts)-1 && strings.HasSuffix(part.Lit, " ") {
			return false
		}
		if i+1 < len(s.Parts) && s.Parts[i+1].Expr != nil &&
			(strings.HasSuffix(part.Lit, `\`) || strings.HasSuffix(part.Lit, "{")) {
			return false
		}
	}
	return true
}

// shouldWrapInterpolated reports whether an overflowing single-quoted
// interpolated string may be rewritten as a triple-quote without
// altering its value.
func (w *formatter) shouldWrapInterpolated(s *InterpolatedString) bool {
	if !w.canWrapInterpolated(s) {
		return false
	}
	width := w.interpolatedInlineWidth(s)
	return width >= 0 && w.column()+width > w.maxColumn
}

// interpolatedHasSpace reports whether any literal run contains a space,
// which picks the folded form over the joined form when wrapping.
func (w *formatter) interpolatedHasSpace(s *InterpolatedString) bool {
	for _, part := range s.Parts {
		if part.Expr == nil && strings.ContainsRune(part.Lit, ' ') {
			return true
		}
	}
	return false
}

func (w *formatter) interpolatedInlineWidth(s *InterpolatedString) int {
	if isMultilineInterpolated(s) {
		return -1
	}
	opener, closer, esc := "$'", "'", escapeInterpolatedLiteral
	if s.Form == StringTripleQuoteSingleLine {
		opener, closer, esc = "$'''", "'''", escapeTripleInterpolatedLiteral
	}
	n := len(opener) + len(closer)
	for _, part := range s.Parts {
		if part.Expr == nil {
			n += len(esc(part.Lit))
			continue
		}
		ew := w.singleLineWidth(part.Expr)
		if ew < 0 {
			return -1
		}
		n += len("{{ ") + ew + len(" }}")
		if part.Verb != "" {
			n += 1 + len(part.Verb)
		}
	}
	return n
}

// paddedSentinel returns a spaceless marker for slot idx, padded to width
// columns with a filler byte so the wrap measures the slot at its true
// rendered width. NUL delimits the index and \x01 is the filler; neither
// is a space nor a join break character, so neither fold nor join splits
// it, and neither occurs in source.
func paddedSentinel(idx, width int) string {
	prefix := "\x00" + strconv.Itoa(idx) + ":"
	pad := max(width-len(prefix)-1, 0)
	return prefix + strings.Repeat("\x01", pad) + "\x00"
}

// substituteSentinels replaces each paddedSentinel run in s with the
// matching slot source.
func substituteSentinels(s string, slotSrc []string) string {
	if !strings.ContainsRune(s, 0) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] != 0 {
			b.WriteByte(s[i])
			i++
			continue
		}
		end := strings.IndexByte(s[i+1:], 0)
		if end < 0 {
			b.WriteByte(s[i])
			i++
			continue
		}
		inner := s[i+1 : i+1+end]
		if numStr, rest, ok := strings.Cut(inner, ":"); ok && isAllByte(rest, 1) {
			if idx, err := strconv.Atoi(numStr); err == nil && idx >= 0 && idx < len(slotSrc) {
				b.WriteString(slotSrc[idx])
				i = i + 1 + end + 1
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func isAllByte(s string, want byte) bool {
	for i := range len(s) {
		if s[i] != want {
			return false
		}
	}
	return true
}

// writeEscapedOpenBraces escapes a run of consecutive `{` characters
// so no bare `{{` opens a slot and no run of two or more braces leaves a
// trailing unescaped `{` before a following `{{` slot.
func writeEscapedOpenBraces(b *strings.Builder, count int) {
	if count == 1 {
		b.WriteByte('{')
		return
	}
	if count%2 == 1 {
		b.WriteByte('{')
	}
	for range count / 2 {
		b.WriteString(`\{{`)
	}
}

// escapeTripleInterpolatedLiteral renders a literal run for a triple-
// quoted interpolated string: the body is raw, so only a `{{` is escaped
// (to `\{{`) so it does not reopen a slot when re-parsed.
func escapeTripleInterpolatedLiteral(s string) string {
	if !strings.Contains(s, "{{") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] == '{' {
			j := i
			for j < len(s) && s[j] == '{' {
				j++
			}
			writeEscapedOpenBraces(&b, j-i)
			i = j
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// escapeInterpolatedLiteral renders a literal run back to its source
// form. It is the inverse of the interpolated-literal decoder: the
// recognized escapes are re-applied, and a `{{` is written as `\{{` so
// it does not reopen a slot when re-parsed. A single `{` stays literal.
func escapeInterpolatedLiteral(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		switch c := s[i]; c {
		case '\\':
			b.WriteString(`\\`)
		case '\'':
			b.WriteString(`\'`)
		case '\n':
			b.WriteString(`\n`)
		case '\t':
			b.WriteString(`\t`)
		case '\r':
			b.WriteString(`\r`)
		case 0:
			b.WriteString(`\0`)
		case '{':
			j := i
			for j < len(s) && s[j] == '{' {
				j++
			}
			writeEscapedOpenBraces(&b, j-i)
			i = j
			continue
		default:
			b.WriteByte(c)
		}
		i++
	}
	return b.String()
}

// writeConditional renders `if cond then a else b` inline when it fits;
// otherwise it breaks before then and else, indented one step under the
// if.
func (w *formatter) writeConditional(c *Conditional, indent string) error {
	if w.fitsOnLine(c, w.column()) {
		return w.writeConditionalInline(c)
	}
	inner := indent + fmtStep
	w.buf.WriteString("if ")
	if err := w.writeParens(c.Cond, exprLevelParens(c.Cond), indent); err != nil {
		return err
	}
	w.buf.WriteByte('\n')
	w.buf.WriteString(inner)
	w.buf.WriteString("then ")
	if err := w.writeExpr(c.Then, inner); err != nil {
		return err
	}
	w.buf.WriteByte('\n')
	w.buf.WriteString(inner)
	w.buf.WriteString("else ")
	return w.writeExpr(c.Else, inner)
}

func (w *formatter) writeConditionalInline(c *Conditional) error {
	w.buf.WriteString("if ")
	if err := w.writeParens(c.Cond, exprLevelParens(c.Cond), ""); err != nil {
		return err
	}
	w.buf.WriteString(" then ")
	if err := w.writeExpr(c.Then, ""); err != nil {
		return err
	}
	w.buf.WriteString(" else ")
	return w.writeExpr(c.Else, "")
}

// writeComprehension renders a list or map comprehension inline when it
// fits; otherwise it puts the header, body, and filter on their own
// lines indented one step in.
func (w *formatter) writeComprehension(c *Comprehension, indent string) error {
	if w.fitsOnLine(c, w.column()) {
		return w.writeComprehensionInline(c)
	}
	open, closer := comprehensionDelims(c.Kind)
	inner := indent + fmtStep
	w.buf.WriteString(open)
	w.buf.WriteByte('\n')
	w.lastLine = c.S.Start.Line
	hasComments := w.hasCommentInSpan(c.S.Start.Offset, c.S.End.Offset)
	hasSource := w.comprehensionHasSource(c)
	if hasComments && c.Source != nil && c.Source.Span().Start.Offset > 0 {
		w.flushBefore(c.Source.Span().Start.Offset, inner)
	}
	w.buf.WriteString(inner)
	if err := w.writeComprehensionHeader(c, inner); err != nil {
		return err
	}
	bodyStart := c.Value
	if c.Kind == CompMap && c.Key != nil {
		bodyStart = c.Key
	}
	if hasComments && c.Source != nil {
		if hasSource {
			nextOffset := c.S.End.Offset - 1
			if bodyStart != nil {
				nextOffset, _ = w.exprSourceStart(bodyStart, c.Source.Span().Start.Offset)
			}
			w.lastLine = w.exprSourceEndLine(c.Source, nextOffset)
		} else {
			w.lastLine = valueEndLine(c.Source)
		}
		w.flushTrailingOnLine(w.lastLine)
	}
	w.buf.WriteByte('\n')
	if hasComments && bodyStart != nil && bodyStart.Span().Start.Offset > 0 {
		w.flushBefore(bodyStart.Span().Start.Offset, inner)
	}
	w.buf.WriteString(inner)
	if err := w.writeComprehensionBody(c, inner); err != nil {
		return err
	}
	if hasComments && c.Value != nil {
		if hasSource {
			nextOffset := c.S.End.Offset - 1
			if c.Filter != nil {
				filterStart, _ := w.exprSourceStart(c.Filter, c.Value.Span().Start.Offset)
				nextOffset = w.comprehensionWhenOffset(c.Value.Span().Start.Offset, filterStart)
			}
			w.lastLine = w.exprSourceEndLine(c.Value, nextOffset)
		} else {
			w.lastLine = valueEndLine(c.Value)
		}
		w.flushTrailingOnLine(w.lastLine)
	}
	if c.Filter != nil {
		w.buf.WriteByte('\n')
		if hasComments && c.Filter.Span().Start.Offset > 0 {
			w.flushBefore(c.Filter.Span().Start.Offset, inner)
		}
		w.buf.WriteString(inner)
		w.buf.WriteString("when ")
		if err := w.writeParens(c.Filter, exprLevelParens(c.Filter), inner); err != nil {
			return err
		}
		if hasComments {
			if hasSource {
				w.lastLine = w.exprSourceEndLine(c.Filter, c.S.End.Offset-1)
			} else {
				w.lastLine = valueEndLine(c.Filter)
			}
			w.flushTrailingOnLine(w.lastLine)
		}
	}
	w.buf.WriteByte('\n')
	if hasComments {
		w.flushBefore(c.S.End.Offset, inner)
	}
	w.buf.WriteString(indent)
	w.buf.WriteString(closer)
	if c.S.End.Line > 0 {
		w.lastLine = c.S.End.Line
	}
	return nil
}

func (w *formatter) comprehensionHasSource(c *Comprehension) bool {
	if len(w.source) == 0 || c.S.Start.Offset < 0 || c.S.End.Offset <= c.S.Start.Offset ||
		c.S.End.Offset > len(w.source) {
		return false
	}
	open, closer := byte('['), byte(']')
	if c.Kind == CompMap {
		open, closer = '{', '}'
	}
	return w.source[c.S.Start.Offset] == open && w.source[c.S.End.Offset-1] == closer
}

func (w *formatter) comprehensionWhenOffset(minOffset, filterStart int) int {
	if len(w.source) == 0 || minOffset < 0 || filterStart <= minOffset ||
		filterStart > len(w.source) {
		return filterStart
	}
	for offset := filterStart - 1; offset >= minOffset; offset-- {
		if commentStart, ok := w.sourceCommentStart(offset, minOffset, filterStart); ok {
			offset = commentStart
			continue
		}
		switch w.source[offset] {
		case ' ', '\t', '\r', '\n':
			continue
		}
		if offset >= minOffset+3 && string(w.source[offset-3:offset+1]) == "when" {
			return offset - 3
		}
		break
	}
	return filterStart
}

func (w *formatter) writeComprehensionInline(c *Comprehension) error {
	open, closer := comprehensionDelims(c.Kind)
	w.buf.WriteString(open)
	w.buf.WriteByte(' ')
	if err := w.writeComprehensionHeader(c, ""); err != nil {
		return err
	}
	w.buf.WriteByte(' ')
	if err := w.writeComprehensionBody(c, ""); err != nil {
		return err
	}
	if c.Filter != nil {
		w.buf.WriteString(" when ")
		if err := w.writeParens(c.Filter, exprLevelParens(c.Filter), ""); err != nil {
			return err
		}
	}
	w.buf.WriteByte(' ')
	w.buf.WriteString(closer)
	return nil
}

// writeComprehensionHeader writes `for <names> in <source> :`.
func (w *formatter) writeComprehensionHeader(c *Comprehension, indent string) error {
	w.buf.WriteString("for ")
	w.buf.WriteString(strings.Join(c.Names, ", "))
	w.buf.WriteString(" in ")
	if err := w.writeParens(c.Source, exprLevelParens(c.Source), indent); err != nil {
		return err
	}
	w.buf.WriteString(" :")
	return nil
}

// writeComprehensionBody writes the produced element: `value` for a
// list, `key => value` for a map, with a trailing `...` when grouping.
func (w *formatter) writeComprehensionBody(c *Comprehension, indent string) error {
	if c.Kind == CompMap {
		if err := w.writeParens(c.Key, exprLevelParens(c.Key), indent); err != nil {
			return err
		}
		w.buf.WriteString(" => ")
	}
	if err := w.writeExpr(c.Value, indent); err != nil {
		return err
	}
	if c.Group {
		w.buf.WriteString("...")
	}
	return nil
}

func comprehensionDelims(kind ComprehensionKind) (string, string) {
	if kind == CompMap {
		return "{", "}"
	}
	return "[", "]"
}

func (w *formatter) writeString(s *StringLit, indent string) error {
	switch {
	case s.Form == StringTripleQuoteSingleLine && canTripleQuoteSingleLine(s.Value):
		w.buf.WriteString("'''")
		w.buf.WriteString(s.Value)
		w.buf.WriteString("'''")
		return nil
	case isMultilineStringLit(s):
		return w.writeMultilineString(s, indent)
	}
	if s.Form == StringSingleQuoted && w.wrapStrings && w.shouldWrapSingleQuoted(s) {
		if strings.ContainsRune(s.Value, ' ') {
			return w.writeFoldedTriple(s.Value, indent, false)
		}
		return w.writeJoinedTriple(s.Value, indent, false)
	}
	w.buf.WriteString(renderString(s.Value))
	return nil
}

func isMultilineStringLit(s *StringLit) bool {
	return s.Form.IsMultiLine() && !strings.ContainsRune(s.Value, '\r')
}

func isMultilineInterpolated(s *InterpolatedString) bool {
	if !s.Form.IsMultiLine() {
		return false
	}
	for _, part := range s.Parts {
		if part.Expr == nil && strings.ContainsAny(part.Lit, "\r\x00") {
			return false
		}
	}
	return true
}

// shouldWrapSingleQuoted reports whether a single-quoted string can
// and should be rewritten in folded or joined triple-quote form
// without altering its decoded value.
func (w *formatter) shouldWrapSingleQuoted(s *StringLit) bool {
	if !canWrapStringValue(s.Value) {
		return false
	}
	return w.column()+stringInlineWidth(s) > w.maxColumn
}

func canWrapStringValue(v string) bool {
	if strings.Contains(v, "'''") ||
		strings.Contains(v, "  ") ||
		strings.ContainsAny(v, "\n\r\t\x00") {
		return false
	}
	if strings.HasPrefix(v, " ") || strings.HasSuffix(v, " ") {
		return false
	}
	return true
}

func canTripleQuoteSingleLine(v string) bool {
	return !strings.Contains(v, "'''") && !strings.ContainsAny(v, "\n\r")
}

func (w *formatter) writeMultilineString(s *StringLit, indent string) error {
	switch s.Form {
	case StringLiteralClip:
		return w.writeLiteralTriple(s.Value, indent, true)
	case StringLiteralStrip:
		return w.writeLiteralTriple(s.Value, indent, false)
	case StringFoldedClip:
		return w.writeFoldedTriple(s.Value, indent, true)
	case StringFoldedStrip:
		return w.writeFoldedTriple(s.Value, indent, false)
	case StringJoinedClip:
		return w.writeJoinedTriple(s.Value, indent, true)
	case StringJoinedStrip:
		return w.writeJoinedTriple(s.Value, indent, false)
	}
	return fmt.Errorf("format: unexpected string form %v", s.Form)
}

func (w *formatter) writeLiteralTriple(value, indent string, clip bool) error {
	body := value
	sigil := "|-"
	if clip {
		body = strings.TrimSuffix(body, "\n")
		sigil = "|"
	}
	inner := indent + fmtStep
	w.buf.WriteString("'''")
	w.buf.WriteString(sigil)
	w.buf.WriteByte('\n')
	if value != "" {
		for line := range strings.SplitSeq(body, "\n") {
			if line == "" {
				w.buf.WriteByte('\n')
				continue
			}
			w.buf.WriteString(inner)
			w.buf.WriteString(line)
			w.buf.WriteByte('\n')
		}
	}
	w.buf.WriteString(inner)
	w.buf.WriteString("'''")
	return nil
}

func (w *formatter) writeFoldedTriple(value, indent string, clip bool) error {
	body := value
	sigil := ">-"
	if clip {
		body = strings.TrimSuffix(body, "\n")
		sigil = ">"
	}
	inner := indent + fmtStep
	w.buf.WriteString("'''")
	w.buf.WriteString(sigil)
	w.buf.WriteByte('\n')
	width := max(w.maxColumn-len(inner), 1)
	for i, seg := range strings.Split(body, "\n") {
		if i > 0 {
			w.buf.WriteByte('\n')
		}
		if seg == "" {
			continue
		}
		if seg[0] == ' ' || seg[0] == '\t' {
			w.buf.WriteString(inner)
			w.buf.WriteString(seg)
			w.buf.WriteByte('\n')
			continue
		}
		for _, line := range wordWrap(seg, width) {
			w.buf.WriteString(inner)
			w.buf.WriteString(line)
			w.buf.WriteByte('\n')
		}
	}
	w.buf.WriteString(inner)
	w.buf.WriteString("'''")
	return nil
}

func (w *formatter) writeJoinedTriple(value, indent string, clip bool) error {
	body := value
	sigil := "\\-"
	if clip {
		body = strings.TrimSuffix(body, "\n")
		sigil = "\\"
	}
	inner := indent + fmtStep
	w.buf.WriteString("'''")
	w.buf.WriteString(sigil)
	w.buf.WriteByte('\n')
	width := max(w.maxColumn-len(inner), 1)
	for _, line := range smartColumnBreak(body, width) {
		for _, part := range splitJoinedTripleLine(line) {
			w.buf.WriteString(inner)
			w.buf.WriteString(part)
			w.buf.WriteByte('\n')
		}
	}
	w.buf.WriteString(inner)
	w.buf.WriteString("'''")
	return nil
}

// wordWrap breaks s at spaces into lines of roughly equal length. It
// first finds the fewest lines that fit within width (greedy word-wrap
// is optimal for that), then the smallest per-line cap that still hits
// that line count, so the lines come out as even as the word
// boundaries allow. This mirrors the even distribution the joined-mode
// wrapper produces. A word longer than width gets its own line and
// overflows; mid-word breaks are never introduced.
func wordWrap(s string, width int) []string {
	if s == "" {
		return nil
	}
	if width < 1 {
		width = 1
	}
	lines := wordWrapAt(s, width)
	if len(lines) <= 1 {
		return lines
	}
	target := len(lines)
	lo, hi := 1, width
	for lo < hi {
		mid := (lo + hi) / 2
		if len(wordWrapAt(s, mid)) <= target {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return wordWrapAt(s, lo)
}

// wordWrapAt is greedy word-wrap: each line takes as many space-separated
// words as fit within width, breaking at the last safe space that fits. A
// word longer than width gets its own line and exceeds width.
func wordWrapAt(s string, width int) []string {
	if s == "" {
		return nil
	}
	if width < 1 {
		width = 1
	}
	var lines []string
	for utf8.RuneCountInString(s) > width {
		limit := byteOffsetAtRune(s, width+1)
		breakAt := lastFoldBreak(s, limit)
		if breakAt < 0 {
			breakAt = nextFoldBreak(s, limit)
			if breakAt < 0 {
				break
			}
		}
		lines = append(lines, s[:breakAt])
		s = s[breakAt+1:]
	}
	if s != "" {
		lines = append(lines, s)
	}
	return lines
}

// isFoldBreakAt reports whether breaking folded-string text at index k
// preserves the decoded value and avoids starting the next line with a
// closing triple quote.
func isFoldBreakAt(s string, k int) bool {
	if k <= 0 || k >= len(s)-1 || s[k] != ' ' {
		return false
	}
	if s[k-1] == ' ' || s[k-1] == '\t' || s[k+1] == ' ' || s[k+1] == '\t' {
		return false
	}
	return !isTripleCloseLine(s[k+1:])
}

func lastFoldBreak(s string, limit int) int {
	for k := min(limit, len(s)) - 1; k > 0; k-- {
		if isFoldBreakAt(s, k) {
			return k
		}
	}
	return -1
}

func nextFoldBreak(s string, start int) int {
	for k := max(start, 1); k < len(s)-1; k++ {
		if isFoldBreakAt(s, k) {
			return k
		}
	}
	return -1
}

// splitJoinedTripleLine breaks a joined-mode line when a raw triple-quote
// closer would start the line or when a trailing `\` or `{` sits right
// before an interpolation sentinel, which would otherwise merge with `{{`
// on re-parse.
func splitJoinedTripleLine(line string) []string {
	var out []string
	for len(line) > 0 {
		if isTripleCloseLine(line) {
			split := strings.Index(line, "'''") + 2
			out = append(out, line[:split])
			line = line[split:]
			continue
		}
		split := joinedSentinelSplit(line)
		if split <= 0 {
			out = append(out, line)
			break
		}
		out = append(out, line[:split])
		line = line[split:]
	}
	return out
}

func joinedSentinelSplit(line string) int {
	for i := 0; i < len(line); {
		if line[i] != 0 {
			i++
			continue
		}
		end := strings.IndexByte(line[i+1:], 0)
		if end < 0 {
			return -1
		}
		if i > 0 && (line[i-1] == '\\' || line[i-1] == '{') {
			return i
		}
		i = i + 1 + end + 1
	}
	return -1
}

// isTripleCloseLine reports whether line would close a multi-line
// triple-quoted string in the grammar.
func isTripleCloseLine(line string) bool {
	trimmed := strings.TrimLeft(line, " \t")
	if !strings.HasPrefix(trimmed, "'''") {
		return false
	}
	if len(trimmed) == 3 {
		return true
	}
	switch trimmed[3] {
	case ' ', '\t', ',', ')', '}', ']', '#', '\r', '\n':
		return true
	}
	return false
}

func byteOffsetAtRune(s string, n int) int {
	count := 0
	for i := range s {
		if count == n {
			return i
		}
		count++
	}
	return len(s)
}

// joinedBreakChars are byte values smartColumnBreak prefers to break
// after when wrapping a joined-mode value. The set covers the common
// punctuation in URLs, ARNs, query strings, and similar punctuated
// strings.
const joinedBreakChars = "/?&#:;.,|@=_-+"

type breakToken struct {
	start      int
	end        int
	cols       int
	breakAfter bool
}

// tokenizeForJoinedBreak splits s into atomic units so joined-mode
// wrapping never splits a UTF-8 rune, an interpolation sentinel, or
// leaves trailing spaces or tabs at the end of a wrapped line.
func tokenizeForJoinedBreak(s string) []breakToken {
	tokens := make([]breakToken, 0, len(s))
	for i := 0; i < len(s); {
		wsStart := i
		wsCols := 0
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
			wsCols++
		}
		if i == len(s) {
			if len(tokens) > 0 {
				last := &tokens[len(tokens)-1]
				last.end = len(s)
				last.cols += wsCols
				last.breakAfter = false
			} else {
				tokens = append(tokens, breakToken{
					start: wsStart,
					end:   len(s),
					cols:  wsCols,
				})
			}
			break
		}
		if s[i] == 0 {
			end := strings.IndexByte(s[i+1:], 0)
			if end >= 0 {
				tokEnd := i + 1 + end + 1
				tokens = append(tokens, breakToken{
					start: wsStart,
					end:   tokEnd,
					cols:  wsCols + (tokEnd - i),
				})
				i = tokEnd
				continue
			}
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		tokens = append(tokens, breakToken{
			start:      wsStart,
			end:        i + size,
			cols:       wsCols + 1,
			breakAfter: size == 1 && isJoinedBreakChar(s[i]),
		})
		i += size
	}
	return tokens
}

func joinedLinesNeeded(tokens []breakToken, cap int) int {
	if len(tokens) == 0 {
		return 0
	}
	lines := 1
	cur := 0
	for _, tok := range tokens {
		if cur > 0 && cur+tok.cols > cap {
			lines++
			cur = tok.cols
		} else {
			cur += tok.cols
		}
	}
	return lines
}

// smartColumnBreak chops s into chunks that each fit within maxWidth
// and aim to be of similar length, respecting UTF-8 rune and sentinel
// boundaries. It picks the smallest line count that satisfies the width
// budget, then walks each ideal split point and prefers a position one
// past a joinedBreakChars character within half of the target length.
func smartColumnBreak(s string, maxWidth int) []string {
	if s == "" {
		return nil
	}
	if maxWidth < 1 {
		maxWidth = 1
	}
	tokens := tokenizeForJoinedBreak(s)
	cumCols := make([]int, len(tokens)+1)
	for i, tok := range tokens {
		cumCols[i+1] = cumCols[i] + tok.cols
	}
	total := cumCols[len(tokens)]
	if total <= maxWidth {
		return []string{s}
	}
	n := joinedLinesNeeded(tokens, maxWidth)
	target := (total + n - 1) / n
	tolerance := max(target/2, 1)
	var lines []string
	posIdx := 0
	for i := 1; i < n && posIdx < len(tokens)-1; i++ {
		posCol := cumCols[posIdx]
		if total-posCol <= maxWidth {
			break
		}
		hardMaxIdx := posIdx + 1
		for hardMaxIdx < len(tokens)-1 && cumCols[hardMaxIdx+1]-posCol <= maxWidth {
			hardMaxIdx++
		}
		hardMinCol := total - (n-i)*maxWidth
		hardMinIdx := posIdx + 1
		for hardMinIdx < len(tokens)-1 && cumCols[hardMinIdx] < hardMinCol {
			hardMinIdx++
		}
		if hardMinIdx > hardMaxIdx {
			hardMaxIdx = hardMinIdx
		}
		idealCol := min(posCol+target, cumCols[hardMaxIdx])
		breakIdx := findJoinedBreak(tokens, cumCols, idealCol, tolerance, hardMinIdx, hardMaxIdx)
		lines = append(lines, s[tokens[posIdx].start:tokens[breakIdx].start])
		posIdx = breakIdx
	}
	if posIdx < len(tokens) {
		lines = append(lines, s[tokens[posIdx].start:])
	}
	return lines
}

func findJoinedBreak(
	tokens []breakToken,
	cumCols []int,
	idealCol, tolerance, hardMinIdx, hardMaxIdx int,
) int {
	loCol := idealCol - tolerance
	hiCol := idealCol + tolerance
	best := -1
	bestDist := 0
	for j := hardMinIdx; j <= hardMaxIdx; j++ {
		col := cumCols[j]
		if col < loCol || col > hiCol {
			continue
		}
		if !tokens[j-1].breakAfter {
			continue
		}
		dist := col - idealCol
		if dist < 0 {
			dist = -dist
		}
		if best < 0 || dist < bestDist {
			best = j
			bestDist = dist
		}
	}
	if best >= 0 {
		return best
	}
	idealIdx := hardMinIdx
	idealDist := cumCols[hardMinIdx] - idealCol
	if idealDist < 0 {
		idealDist = -idealDist
	}
	for j := hardMinIdx + 1; j <= hardMaxIdx; j++ {
		dist := cumCols[j] - idealCol
		if dist < 0 {
			dist = -dist
		}
		if dist < idealDist {
			idealIdx = j
			idealDist = dist
		}
	}
	return idealIdx
}

func isJoinedBreakChar(b byte) bool {
	return strings.IndexByte(joinedBreakChars, b) >= 0
}

func (w *formatter) writeObject(o *ObjectLit, indent string) error {
	if len(o.Fields) == 0 {
		w.writeEmptyDelimited(o.S, indent, '{', '}')
		return nil
	}
	if w.fitsOnLine(o, w.column()) {
		return w.writeObjectInline(o)
	}
	inner := indent + fmtStep
	w.buf.WriteByte('{')
	w.buf.WriteByte('\n')
	w.lastLine = o.S.Start.Line
	endOffset := o.S.End.Offset
	if endOffset > 0 {
		endOffset--
	}
	if err := w.writeFields(o.Fields, inner, endOffset); err != nil {
		return err
	}
	w.flushBefore(o.S.End.Offset, inner)
	w.buf.WriteString(indent)
	w.buf.WriteByte('}')
	w.lastLine = o.S.End.Line
	return nil
}

func (w *formatter) writeObjectInline(o *ObjectLit) error {
	w.buf.WriteString("{ ")
	for i, f := range o.Fields {
		if i > 0 {
			w.buf.WriteString(", ")
		}
		if f.Decl != nil {
			return fmt.Errorf("format: declaration body cannot appear inside an inline object")
		}
		w.buf.WriteString(renderFieldKey(f.Key))
		w.buf.WriteString(": ")
		if err := w.writeExpr(f.Value, ""); err != nil {
			return err
		}
	}
	w.buf.WriteString(" }")
	return nil
}

func (w *formatter) writeSelectorBody(body *ObjectLit, indent string) error {
	if body == nil {
		w.buf.WriteString("{}")
		return nil
	}
	if len(body.Fields) == 0 {
		w.writeEmptyDelimited(body.S, indent, '{', '}')
		return nil
	}
	inner := indent + fmtStep
	w.buf.WriteByte('{')
	w.buf.WriteByte('\n')
	w.lastLine = body.S.Start.Line
	endOffset := body.S.End.Offset
	if endOffset > 0 {
		endOffset--
	}
	if err := w.writeFields(body.Fields, inner, endOffset); err != nil {
		return err
	}
	w.flushBefore(body.S.End.Offset, inner)
	w.buf.WriteString(indent)
	w.buf.WriteByte('}')
	w.lastLine = body.S.End.Line
	return nil
}

// writeEmptyDelimited renders a collection with no elements. A comment
// kept between the delimiters stays on its own indented line so its
// placement is preserved; with nothing inside, the empty pair is written
// inline.
func (w *formatter) writeEmptyDelimited(s Span, indent string, opening, closing byte) {
	if !w.hasCommentInSpan(s.Start.Offset, s.End.Offset) {
		w.buf.WriteByte(opening)
		w.buf.WriteByte(closing)
		return
	}
	w.buf.WriteByte(opening)
	w.buf.WriteByte('\n')
	w.lastLine = s.Start.Line
	w.flushBefore(s.End.Offset, indent+fmtStep)
	w.buf.WriteString(indent)
	w.buf.WriteByte(closing)
	w.lastLine = s.End.Line
}

func (w *formatter) writeArray(a *ArrayLit, indent string) error {
	if len(a.Elements) == 0 {
		w.writeEmptyDelimited(a.S, indent, '[', ']')
		return nil
	}
	if w.fitsOnLine(a, w.column()) {
		return w.writeArrayInline(a)
	}
	inner := indent + fmtStep
	w.buf.WriteByte('[')
	w.buf.WriteByte('\n')
	w.lastLine = a.S.Start.Line
	hasComments := w.hasCommentInSpan(a.S.Start.Offset, a.S.End.Offset)
	if !hasComments && w.elementsArePackableAtoms(a.Elements, len(inner)) {
		return w.writeArrayPacked(a, indent, inner)
	}
	return w.writeArrayPerLine(a, indent, inner)
}

func (w *formatter) writeArrayInline(a *ArrayLit) error {
	w.buf.WriteByte('[')
	for i, elem := range a.Elements {
		if i > 0 {
			w.buf.WriteString(", ")
		}
		if err := w.writeExpr(elem, ""); err != nil {
			return err
		}
	}
	w.buf.WriteByte(']')
	return nil
}

func (w *formatter) arrayElemsStartOffset(a *ArrayLit) (int, bool) {
	if len(w.source) == 0 {
		return 0, false
	}
	open := a.S.Start.Offset
	if open < 0 || open >= len(w.source) || w.source[open] != '[' {
		return 0, false
	}
	return open + 1, true
}

func (w *formatter) writeArrayPerLine(a *ArrayLit, indent, inner string) error {
	minOffset, hasSource := w.arrayElemsStartOffset(a)
	endOffset := a.S.End.Offset
	if endOffset > 0 {
		endOffset--
	}
	for i, elem := range a.Elements {
		startLine := elem.Span().Start.Line
		if hasSource {
			_, startLine = w.exprSourceStart(elem, minOffset)
		}
		w.flushBefore(elem.Span().Start.Offset, inner)
		w.maybeBlankLine(startLine)
		w.buf.WriteString(inner)
		if err := w.writeExpr(elem, inner); err != nil {
			return err
		}
		w.buf.WriteByte(',')
		if hasSource {
			nextOffset := endOffset
			if i+1 < len(a.Elements) {
				nextOffset, _ = w.exprSourceStart(a.Elements[i+1], elem.Span().Start.Offset)
			}
			w.lastLine = w.exprSourceEndLine(elem, nextOffset)
		} else {
			w.lastLine = valueEndLine(elem)
		}
		w.flushTrailingOnLine(w.lastLine)
		w.buf.WriteByte('\n')
		minOffset = elem.Span().Start.Offset
	}
	w.flushBefore(a.S.End.Offset, inner)
	w.buf.WriteString(indent)
	w.buf.WriteByte(']')
	w.lastLine = a.S.End.Line
	return nil
}

// writeArrayPacked groups atom elements onto lines whose widths are
// as even as possible, with a trailing comma on every element.
// Comments inside the array force the per-line path instead, so this
// code path never has to interleave them.
func (w *formatter) writeArrayPacked(a *ArrayLit, indent, inner string) error {
	widths := make([]int, len(a.Elements))
	for i, e := range a.Elements {
		widths[i] = w.singleLineWidth(e) + 1
	}
	budget := w.maxColumn - len(inner)
	cap := evenLineCap(widths, budget)

	w.buf.WriteString(inner)
	if err := w.writeExpr(a.Elements[0], inner); err != nil {
		return err
	}
	w.buf.WriteByte(',')
	col := widths[0]
	for i := 1; i < len(a.Elements); i++ {
		proposed := col + 1 + widths[i]
		if proposed > cap {
			w.buf.WriteByte('\n')
			w.buf.WriteString(inner)
			col = widths[i]
		} else {
			w.buf.WriteByte(' ')
			col = proposed
		}
		if err := w.writeExpr(a.Elements[i], inner); err != nil {
			return err
		}
		w.buf.WriteByte(',')
	}
	w.buf.WriteByte('\n')
	w.buf.WriteString(indent)
	w.buf.WriteByte(']')
	w.lastLine = a.S.End.Line
	return nil
}

// evenLineCap returns the smallest per-line cap within budget that fits
// the items into the same number of lines as a greedy pack at budget
// would. Items are separated by a single space within a line; each width
// already includes its trailing comma. An item wider than budget stays
// on its own line without widening the cap for other lines.
func evenLineCap(widths []int, budget int) int {
	if len(widths) <= 1 || budget <= 0 {
		return budget
	}
	maxFit := 0
	for _, w := range widths {
		if w <= budget && w > maxFit {
			maxFit = w
		}
	}
	if maxFit == 0 {
		return budget
	}
	lines := linesNeeded(widths, budget)
	lo, hi := maxFit, budget
	for lo < hi {
		mid := (lo + hi) / 2
		if linesNeeded(widths, mid) <= lines {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return lo
}

func linesNeeded(widths []int, cap int) int {
	if len(widths) == 0 {
		return 0
	}
	lines := 1
	cur := widths[0]
	for i := 1; i < len(widths); i++ {
		if cur+1+widths[i] > cap {
			lines++
			cur = widths[i]
		} else {
			cur += 1 + widths[i]
		}
	}
	return lines
}

func (w *formatter) isPackableAtom(e Expr, innerLen int) bool {
	switch x := e.(type) {
	case *NumberLit, *BoolLit, *NullLit, *Ident:
		return true
	case *StringLit:
		if isMultilineStringLit(x) {
			return false
		}
		if w.wrapStrings && x.Form == StringSingleQuoted &&
			canWrapStringValue(x.Value) && innerLen+stringInlineWidth(x) > w.maxColumn {
			return false
		}
		return true
	}
	return false
}

func (w *formatter) elementsArePackableAtoms(elems []Expr, innerLen int) bool {
	for _, e := range elems {
		if !w.isPackableAtom(e, innerLen) {
			return false
		}
	}
	return true
}

func (w *formatter) writeDotPath(dp *DotPath, indent string) error {
	if dp.Root != nil {
		w.buf.WriteString(dp.Root.Name)
	}
	for _, seg := range dp.Segments {
		if seg.Splat {
			w.buf.WriteString("[*]")
			continue
		}
		if seg.Index != nil {
			w.buf.WriteByte('[')
			if err := w.writeExpr(seg.Index, indent); err != nil {
				return err
			}
			w.buf.WriteByte(']')
			continue
		}
		if seg.Guarded {
			w.buf.WriteByte('?')
		}
		w.buf.WriteByte('.')
		w.buf.WriteString(seg.Name)
	}
	return nil
}

func (w *formatter) writeCall(c *Call, indent string) error {
	w.writeCallHeader(c)
	if len(c.Args) == 0 {
		w.writeEmptyDelimited(c.S, indent, '(', ')')
		return nil
	}
	// library-config('...') requires a single-quoted string argument in
	// type lowering, so never wrap its path into a triple-quoted string.
	if c.Callee != nil && c.Callee.Name == "library-config" &&
		len(c.Args) == 1 && !w.hasCommentInSpan(c.S.Start.Offset, c.S.End.Offset) {
		if path, ok := c.Args[0].(*StringLit); ok && path.Form == StringSingleQuoted {
			w.buf.WriteByte('(')
			w.buf.WriteString(renderString(path.Value))
			w.buf.WriteByte(')')
			return nil
		}
	}
	w.buf.WriteByte('(')
	if w.callArgsFitInline(c) {
		for i, arg := range c.Args {
			if i > 0 {
				w.buf.WriteString(", ")
			}
			if err := w.writeExpr(arg, indent); err != nil {
				return err
			}
		}
		w.buf.WriteByte(')')
		return nil
	}
	w.buf.WriteByte('\n')
	w.lastLine = c.S.Start.Line
	inner := indent + fmtStep
	hasComments := w.hasCommentInSpan(c.S.Start.Offset, c.S.End.Offset)
	if !hasComments && w.elementsArePackableAtoms(c.Args, len(inner)) {
		return w.writeCallArgsPacked(c, indent, inner)
	}
	return w.writeCallArgsPerLine(c, indent, inner)
}

func (w *formatter) writeCallHeader(c *Call) {
	switch {
	case c.Library != nil && c.Func != nil:
		w.buf.WriteString(c.Library.Name)
		w.buf.WriteByte('.')
		w.buf.WriteString(c.Func.Name)
	case c.Callee != nil:
		w.buf.WriteString(c.Callee.Name)
	}
}

// callArgsFitInline reports whether the call's args, joined by ", ",
// plus the closing paren, fit on the current line. The header and
// open paren have already been written, so the running column already
// accounts for them.
func (w *formatter) callArgsFitInline(c *Call) bool {
	if w.hasCommentInSpan(c.S.Start.Offset, c.S.End.Offset) {
		return false
	}
	width := 1
	for i, arg := range c.Args {
		aw := w.singleLineWidth(arg)
		if aw < 0 {
			return false
		}
		width += aw
		if i > 0 {
			width += 2
		}
	}
	return w.column()+width <= w.maxColumn
}

func (w *formatter) callArgsStartOffset(c *Call) (int, bool) {
	if len(w.source) == 0 {
		return 0, false
	}
	open := c.S.Start.Offset
	switch {
	case c.Library != nil && c.Func != nil:
		open += len(c.Library.Name) + 1 + len(c.Func.Name)
	case c.Callee != nil:
		open += len(c.Callee.Name)
	default:
		return 0, false
	}
	if open < 0 || open >= len(w.source) || w.source[open] != '(' {
		return 0, false
	}
	return open + 1, true
}

func (w *formatter) writeCallArgsPerLine(c *Call, indent, inner string) error {
	minOffset, hasSource := w.callArgsStartOffset(c)
	endOffset := c.S.End.Offset
	if endOffset > 0 {
		endOffset--
	}
	for i, arg := range c.Args {
		if arg.Span().Start.Offset > 0 {
			startLine := arg.Span().Start.Line
			if hasSource {
				_, startLine = w.exprSourceStart(arg, minOffset)
			}
			w.flushBefore(arg.Span().Start.Offset, inner)
			w.maybeBlankLine(startLine)
		}
		w.buf.WriteString(inner)
		if err := w.writeExpr(arg, inner); err != nil {
			return err
		}
		w.buf.WriteByte(',')
		if hasSource {
			nextOffset := endOffset
			if i+1 < len(c.Args) {
				nextOffset, _ = w.exprSourceStart(c.Args[i+1], arg.Span().Start.Offset)
			}
			w.lastLine = w.exprSourceEndLine(arg, nextOffset)
		} else {
			w.lastLine = valueEndLine(arg)
		}
		w.flushTrailingOnLine(w.lastLine)
		w.buf.WriteByte('\n')
		minOffset = arg.Span().Start.Offset
	}
	if c.S.End.Offset > 0 {
		w.flushBefore(c.S.End.Offset, inner)
	}
	w.buf.WriteString(indent)
	w.buf.WriteByte(')')
	if c.S.End.Line > 0 {
		w.lastLine = c.S.End.Line
	}
	return nil
}

func (w *formatter) writeCallArgsPacked(c *Call, indent, inner string) error {
	widths := make([]int, len(c.Args))
	for i, a := range c.Args {
		widths[i] = w.singleLineWidth(a) + 1
	}
	budget := w.maxColumn - len(inner)
	cap := evenLineCap(widths, budget)

	w.buf.WriteString(inner)
	if err := w.writeExpr(c.Args[0], inner); err != nil {
		return err
	}
	w.buf.WriteByte(',')
	col := widths[0]
	for i := 1; i < len(c.Args); i++ {
		proposed := col + 1 + widths[i]
		if proposed > cap {
			w.buf.WriteByte('\n')
			w.buf.WriteString(inner)
			col = widths[i]
		} else {
			w.buf.WriteByte(' ')
			col = proposed
		}
		if err := w.writeExpr(c.Args[i], inner); err != nil {
			return err
		}
		w.buf.WriteByte(',')
	}
	w.buf.WriteByte('\n')
	w.buf.WriteString(indent)
	w.buf.WriteByte(')')
	if c.S.End.Line > 0 {
		w.lastLine = c.S.End.Line
	}
	return nil
}

func (w *formatter) writeInfix(i *Infix, indent string) error {
	if (i.Op != "||" && i.Op != "&&") || w.fitsOnLine(i, w.column()) {
		return w.writeInfixInline(i, indent)
	}
	operands := appendInfixOperands(nil, i, i.Op)
	inner := indent + fmtStep
	prec := opPrec(i.Op)
	w.buf.WriteString("(\n")
	for idx, operand := range operands {
		w.buf.WriteString(inner)
		if idx > 0 {
			w.buf.WriteString(i.Op)
			w.buf.WriteByte(' ')
		}
		if err := w.writeParens(
			operand,
			operandParens(operand, prec, idx > 0),
			inner,
		); err != nil {
			return err
		}
		w.buf.WriteByte('\n')
	}
	w.buf.WriteString(indent)
	w.buf.WriteByte(')')
	return nil
}

func (w *formatter) writeInfixInline(i *Infix, indent string) error {
	prec := opPrec(i.Op)
	if err := w.writeParens(i.Left, operandParens(i.Left, prec, false), indent); err != nil {
		return err
	}
	w.buf.WriteByte(' ')
	w.buf.WriteString(i.Op)
	w.buf.WriteByte(' ')
	return w.writeParens(i.Right, operandParens(i.Right, prec, true), indent)
}

func appendInfixOperands(out []Expr, expr Expr, op string) []Expr {
	infix, ok := expr.(*Infix)
	if !ok || infix.Op != op {
		return append(out, expr)
	}
	out = appendInfixOperands(out, infix.Left, op)
	return append(out, infix.Right)
}

func (w *formatter) writePrefix(p *Prefix, indent string) error {
	w.buf.WriteString(p.Op)
	return w.writeParens(p.Expr, prefixParens(p.Expr), indent)
}

// writeParens writes e, wrapped in the parens its position requires.
// The parser consumes grouping parens, so the writers put back every
// pair the grammar needs to rebuild the same tree.
func (w *formatter) writeParens(e Expr, parens bool, indent string) error {
	if !parens {
		return w.writeExpr(e, indent)
	}
	w.buf.WriteByte('(')
	if err := w.writeExpr(e, indent); err != nil {
		return err
	}
	w.buf.WriteByte(')')
	return nil
}

// opPrec mirrors the grammar's operator ladder; a larger number binds
// tighter, and ?? binds loosest of all.
func opPrec(op string) int {
	switch op {
	case "*", "/":
		return 6
	case "+", "-":
		return 5
	case "<", "<=", ">", ">=":
		return 4
	case "==", "!=":
		return 3
	case "&&":
		return 2
	case "||":
		return 1
	}
	return 0
}

// operandParens reports whether e needs parens as an operand of an
// infix operator with precedence parent. A looser operator re-binds
// without them; an equally tight one re-binds on the right, since the
// ladder folds left; a conditional parses at operand position only
// inside parens.
func operandParens(e Expr, parent int, right bool) bool {
	switch x := e.(type) {
	case *Infix:
		p := opPrec(x.Op)
		return p < parent || (p == parent && right)
	case *Conditional:
		return true
	}
	return false
}

// prefixParens reports whether e needs parens under a prefix
// operator, which binds tighter than every infix operator.
func prefixParens(e Expr) bool {
	switch e.(type) {
	case *Infix, *Conditional:
		return true
	}
	return false
}

// exprLevelParens reports whether e needs parens at a position the
// grammar parses as Expr rather than Value: an operator chain is
// fine bare, a conditional is not. These positions are a
// conditional's condition, a comprehension's source and map key, and
// a when filter.
func exprLevelParens(e Expr) bool {
	_, ok := e.(*Conditional)
	return ok
}

func (w *formatter) writeTypeExpr(t TypeExpr, indent string) error {
	switch x := t.(type) {
	case *TypeAtomic:
		w.buf.WriteString(x.Name)
	case *TypeList:
		w.buf.WriteString("list(")
		if err := w.writeTypeExpr(x.Elem, indent); err != nil {
			return err
		}
		w.buf.WriteByte(')')
	case *TypeMap:
		w.buf.WriteString("map(")
		if err := w.writeTypeExpr(x.Elem, indent); err != nil {
			return err
		}
		w.buf.WriteByte(')')
	case *TypeObject:
		if x.Open {
			w.buf.WriteString("open(")
			closed := *x
			closed.Open = false
			if err := w.writeTypeObject(&closed, indent); err != nil {
				return err
			}
			w.buf.WriteByte(')')
			return nil
		}
		return w.writeTypeObject(x, indent)
	case *TypeTuple:
		w.buf.WriteString("tuple(")
		for i, elem := range x.Elements {
			if i > 0 {
				w.buf.WriteString(", ")
			}
			if err := w.writeTypeExpr(elem, indent); err != nil {
				return err
			}
		}
		w.buf.WriteByte(')')
	case *TypeOptional:
		w.buf.WriteString("optional(")
		if err := w.writeTypeExpr(x.Elem, indent); err != nil {
			return err
		}
		w.buf.WriteByte(')')
	case *TypeLibraryConfig:
		w.buf.WriteString("library-config(")
		if x.Path == nil {
			w.buf.WriteString("''")
		} else {
			w.buf.WriteString(renderString(x.Path.Value))
		}
		w.buf.WriteByte(')')
	default:
		return fmt.Errorf("format: unsupported type expression %T", t)
	}
	return nil
}

func (w *formatter) writeTypeObject(o *TypeObject, indent string) error {
	if len(o.Fields) == 0 {
		w.buf.WriteString("object(")
		w.writeEmptyDelimited(o.S, indent, '{', '}')
		w.buf.WriteByte(')')
		return nil
	}
	inner := indent + fmtStep
	w.buf.WriteString("object({\n")
	w.lastLine = o.S.Start.Line
	endOffset := o.S.End.Offset
	if endOffset > 0 {
		endOffset--
	}
	for i, field := range o.Fields {
		if field.S.Start.Offset > 0 {
			w.flushBefore(field.S.Start.Offset, inner)
			w.maybeBlankLine(field.S.Start.Line)
		}
		w.buf.WriteString(inner)
		w.buf.WriteString(RenderKey(field.Name))
		w.buf.WriteString(": ")
		var endLine int
		nextOffset := endOffset
		if i+1 < len(o.Fields) {
			nextOffset = o.Fields[i+1].S.Start.Offset
		}
		switch {
		case field.Decl != nil:
			if err := w.writeObject(field.Decl, inner); err != nil {
				return err
			}
			endLine = spanEndLine(field.Decl.S)
		case field.Type != nil:
			if err := w.writeTypeExpr(field.Type, inner); err != nil {
				return err
			}
			endLine = w.exprSourceEndLine(field.Type, nextOffset)
		}
		if endLine > 0 {
			w.lastLine = endLine
			w.flushTrailingOnLine(w.lastLine)
		}
		w.buf.WriteByte('\n')
	}
	if o.S.End.Offset > 0 {
		w.flushBefore(o.S.End.Offset, inner)
	}
	w.buf.WriteString(indent)
	w.buf.WriteString("})")
	if o.S.End.Line > 0 {
		w.lastLine = o.S.End.Line
	}
	return nil
}

// flushBefore emits any pending comments whose start offset is less
// than target on their own line at the given indent, preserving a
// blank-line gap from the prior item when the source had one.
func (w *formatter) flushBefore(target int, indent string) {
	for w.cIdx < len(w.comments) && w.comments[w.cIdx].S.Start.Offset < target {
		c := w.comments[w.cIdx]
		w.maybeBlankLine(c.S.Start.Line)
		w.buf.WriteString(indent)
		w.buf.WriteString(c.Text)
		w.buf.WriteByte('\n')
		w.lastLine = c.S.Start.Line
		w.cIdx++
	}
}

// flushTrailingOnLine emits any pending comments whose start line
// matches the given source line as inline trailing comments,
// separated from the preceding token by two spaces.
func (w *formatter) flushTrailingOnLine(line int) {
	for w.cIdx < len(w.comments) && w.comments[w.cIdx].S.Start.Line == line {
		w.buf.WriteString("  ")
		w.buf.WriteString(w.comments[w.cIdx].Text)
		w.cIdx++
	}
}

// maybeBlankLine emits a single blank separator line when the source
// had at least one blank line between the last emitted item (a
// sibling value, a comment, or a collection's closing delimiter) and
// the line the next token starts on.
func (w *formatter) maybeBlankLine(nextLine int) {
	if w.canonicalExpr {
		return
	}
	if w.lastLine > 0 && nextLine-w.lastLine > 1 {
		w.buf.WriteByte('\n')
	}
}

func valueEndLine(e Expr) int {
	if e == nil {
		return 0
	}
	switch x := e.(type) {
	case *Infix:
		if line := valueEndLine(x.Right); line > 0 {
			return line
		}
	case *Prefix:
		if line := valueEndLine(x.Expr); line > 0 {
			return line
		}
	case *Conditional:
		if line := valueEndLine(x.Else); line > 0 {
			return line
		}
	}
	s := e.Span()
	if s.End.Line > 0 {
		return s.End.Line
	}
	return s.Start.Line
}

func fieldEndLine(field *Field) int {
	if field.Decl == nil {
		return valueEndLine(field.Value)
	}
	if field.Decl.Body != nil {
		return spanEndLine(field.Decl.Body.S)
	}
	return spanEndLine(field.Decl.S)
}

func spanEndLine(s Span) int {
	if s.End.Line > 0 {
		return s.End.Line
	}
	return s.Start.Line
}
