package goschema

import (
	"fmt"
	"go/ast"
	"go/printer"
	"go/token"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/typecheck"
)

// constraintPkgPath is the import path of the package whose builders a Go
// library type uses to declare its constraints. The extractor recognizes
// calls qualified by whatever local name that import is bound to.
const constraintPkgPath = "github.com/cloudboss/unobin/pkg/constraint"

// setConstraintKinds maps a pkg/constraint set-constraint constructor to
// the kind the checker uses. Predicate constructors (Must, When) are not
// here; they carry expressions rather than a field list and are handled
// separately, rendered into the same when/require a UB predicate uses.
var setConstraintKinds = map[string]string{
	"ExactlyOneOf":     "exactly-one-of",
	"AtLeastOneOf":     "at-least-one-of",
	"AtMostOneOf":      "at-most-one-of",
	"RequiredTogether": "required-together",
	"RequiredWith":     "required-with",
	"ForbiddenWith":    "forbidden-with",
}

// lookupConstraints resolves a registration's input type and returns the
// constraint entries declared by its Constraints method, each field
// selector mapped to its kebab input name. A type in another package
// is followed the same way lookupFields does.
func (w *walker) lookupConstraints(ref typeRef) []lang.ConstraintSpec {
	cw := w.walkerForRef(ref)
	if cw == nil {
		return nil
	}
	return cw.constraintsFromType(ref.TypeName)
}

func (w *walker) constraintsFromType(typeName string) []lang.ConstraintSpec {
	return w.constraintsFromTypeSeen(typeName, map[string]bool{})
}

func (w *walker) constraintsFromTypeSeen(
	typeName string, seen map[string]bool,
) []lang.ConstraintSpec {
	method := findMethod(w.files, typeName, "Constraints")
	if method == nil {
		key := w.importPath + "." + typeName
		if seen[key] {
			return nil
		}
		seen[key] = true
		spec := findTypeSpec(w.files, typeName)
		if spec == nil || spec.Assign == token.NoPos {
			return nil
		}
		ref, ok := outputTypeRef(ast.Unparen(spec.Type))
		if !ok {
			return nil
		}
		cw := w.walkerForRef(ref)
		if cw == nil {
			return nil
		}
		return cw.constraintsFromTypeSeen(ref.TypeName, seen)
	}
	source := sourceTypeRef{w: w, expr: ast.NewIdent(typeName)}
	structWalker, structName, resolved := source.structType()
	w.subject = typeName
	scope := constraintScope{}
	if name, ok := receiverName(method); ok {
		root := scopeRoot{
			w: w, typeName: typeName, prefix: "input",
			source: source,
		}
		if resolved {
			root.w, root.typeName = structWalker, structName
		}
		scope[name] = root
	}
	var out []lang.ConstraintSpec
	for _, call := range w.listReturnCalls(
		method.Body, "Constraints method", "constraint", "pkg/constraint") {
		base, message, _ := w.peelMessage(call, scope)
		if w.isForEachCall(base) {
			if message != "" {
				w.addErrf("Message applies to the constraints inside ForEach, not ForEach itself")
				continue
			}
			out = append(out, w.forEachSpecs(base, scope)...)
			continue
		}
		if spec, ok := w.specFromCall(call, scope); ok {
			out = append(out, spec)
		}
	}
	return out
}

// constraintScope maps each identifier a constraint may root a field
// selector at to the type the selector's hops walk from. Extraction
// seeds it with the Constraints method's receiver.
type constraintScope map[string]scopeRoot

// scopeRoot is the type behind one scope identifier, with the walker
// positioned at the package the type lives in. prefix is what the
// identifier stands for in a rendered reference: input for the receiver,
// the splatted list reference (input.replicas[*]) for a ForEach element.
// A scalar root has no type to select fields from; the identifier
// renders as its prefix alone, the element itself.
type scopeRoot struct {
	w              *walker
	typeName       string
	prefix         string
	scalar         bool
	valueType      typecheck.Type
	nullable       bool
	nonNull        map[string]bool
	source         sourceTypeRef
	mapEntry       *scopeRoot
	mapKeyPrefix   string
	mapValuePrefix string
}

func (scope constraintScope) withNonNullFacts(facts map[string]bool) constraintScope {
	if len(facts) == 0 {
		return scope
	}
	out := make(constraintScope, len(scope))
	for name, root := range scope {
		nonNull := maps.Clone(root.nonNull)
		if nonNull == nil {
			nonNull = map[string]bool{}
		}
		maps.Copy(nonNull, facts)
		root.nonNull = nonNull
		out[name] = root
	}
	return out
}

type sourceTypeRef struct {
	w    *walker
	expr ast.Expr
}

// receiverName returns the name a method binds its receiver to. ok is
// false for an unnamed or blank receiver, which cannot be referenced.
func receiverName(fn *ast.FuncDecl) (string, bool) {
	if len(fn.Recv.List) == 0 || len(fn.Recv.List[0].Names) == 0 {
		return "", false
	}
	name := fn.Recv.List[0].Names[0].Name
	if name == "" || name == "_" {
		return "", false
	}
	return name, true
}

// fieldKebabByGoName maps each struct field's Go name to its kebab input
// name, the reverse of what the input schema keys on. It turns a
// v.FieldName selector inside a constraint into the input name the
// checker expects.
func (w *walker) fieldKebabByGoName(typeName string) map[string]string {
	spec := findTypeSpec(w.files, typeName)
	if spec == nil {
		return nil
	}
	st, ok := spec.Type.(*ast.StructType)
	if !ok || st.Fields == nil {
		return nil
	}
	out := map[string]string{}
	for _, fld := range st.Fields.List {
		name, skip, _, _ := parseUBFieldTag(fld.Tag)
		if skip {
			continue
		}
		for _, goName := range fld.Names {
			if !goName.IsExported() {
				continue
			}
			kebab := name
			if kebab == "" {
				kebab = lang.PascalToKebab(goName.Name)
			}
			out[goName.Name] = kebab
		}
	}
	return out
}

// findMethod returns the named method on typeName (pointer or value
// receiver) from the package files, or nil.
func findMethod(files []*ast.File, typeName, methodName string) *ast.FuncDecl {
	for _, f := range files {
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || fn.Name.Name != methodName {
				continue
			}
			if receiverType(fn) == typeName {
				return fn
			}
		}
	}
	return nil
}

func receiverType(fn *ast.FuncDecl) string {
	if len(fn.Recv.List) == 0 {
		return ""
	}
	t := fn.Recv.List[0].Type
	if star, ok := t.(*ast.StarExpr); ok {
		t = star.X
	}
	if id, ok := t.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

// listReturnCalls returns the constructor call expressions in the
// returned slice literal of a function body. context names the body and
// elem the kind of element it declares (with pkgLabel its constructor
// package) for diagnostics. A body that is not a single return of a
// composite literal yields only what its conforming returns hold, with
// a warning; an element that is not a constructor call warns and is
// skipped.
func (w *walker) listReturnCalls(
	body *ast.BlockStmt, context, elem, pkgLabel string,
) []*ast.CallExpr {
	if body == nil {
		return nil
	}
	if !isSingleListReturn(body) {
		w.addWarnf("the %s must be a single return of a %s list", context, elem)
	}
	var calls []*ast.CallExpr
	for _, stmt := range body.List {
		ret, ok := stmt.(*ast.ReturnStmt)
		if !ok || len(ret.Results) != 1 {
			continue
		}
		lit, ok := ret.Results[0].(*ast.CompositeLit)
		if !ok {
			continue
		}
		for _, el := range lit.Elts {
			call, ok := el.(*ast.CallExpr)
			if !ok {
				w.addWarnf("a %s must be a %s constructor call, got %s",
					elem, pkgLabel, renderExpr(el))
				continue
			}
			calls = append(calls, call)
		}
	}
	return calls
}

// isSingleListReturn reports whether a body is exactly one return
// of a composite literal, the only form extraction reads in full.
func isSingleListReturn(body *ast.BlockStmt) bool {
	if len(body.List) != 1 {
		return false
	}
	ret, ok := body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return false
	}
	_, ok = ret.Results[0].(*ast.CompositeLit)
	return ok
}

// isForEachCall reports whether a call is constraint.ForEach, with an
// explicit type instantiation (constraint.ForEach[T]) unwrapped.
func (w *walker) isForEachCall(call *ast.CallExpr) bool {
	fun := call.Fun
	if idx, ok := fun.(*ast.IndexExpr); ok {
		fun = idx.X
	}
	sel, ok := fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "ForEach" {
		return false
	}
	pkg, ok := identName(sel.X)
	return ok && w.importPathFor(pkg, sel.Pos()) == constraintPkgPath
}

// forEachSpecs renders a constraint.ForEach call into the specs of its
// body. A set constraint's element fields root under the list with
// [*], running through the per-element field expansion; a predicate
// renders the element as @each.value with the list as the spec's
// @for-each, running through the iterating predicate check. References
// to the receiver still name top-level fields either way. An inner
// ForEach lowers its set constraints with every enclosing list
// splatted, which the checker expands level by level; a predicate
// inside lowers to a chained @for-each, each Go parameter a level
// binding read as @param.value.
func (w *walker) forEachSpecs(call *ast.CallExpr, scope constraintScope) []lang.ConstraintSpec {
	return w.forEachSpecsAt(call, scope, scope, nil, false)
}

func (w *walker) forEachSpecsAt(
	call *ast.CallExpr,
	scope constraintScope,
	chainScope constraintScope,
	chain []lang.ForEachSpecLevel,
	mapAncestor bool,
) []lang.ConstraintSpec {
	if len(call.Args) != 2 {
		w.addErrf("ForEach takes a list or map field and a function")
		return nil
	}
	list, ok := w.listField(call.Args[0], scope)
	if !ok {
		return nil
	}
	fl, ok := call.Args[1].(*ast.FuncLit)
	if !ok {
		w.addErrf("the ForEach body must be a function literal, got %T", call.Args[1])
		return nil
	}
	param, paramType, ok := singleParam(fl)
	if !ok {
		w.addErrf("the ForEach body must take the element as its one named parameter")
		return nil
	}
	if _, exists := scope[param]; exists {
		w.addErrf("ForEach parameter %q shadows an enclosing name; rename it", param)
		return nil
	}
	paramSource := sourceTypeRef{w: w, expr: paramType}
	if list.isMap {
		var ok bool
		paramSource, ok = paramSource.mapEntryValueType()
		if !ok {
			w.addErrf("ForEach map parameter must be constraint.MapEntry[T], got %s",
				renderExpr(paramType))
			return nil
		}
	}
	if !sameSourceType(paramSource, list.elem.source) {
		w.addErrf("ForEach parameter type %s does not match element type %s for %s",
			renderExpr(paramType), renderExpr(list.elem.source.expr), list.path)
		return nil
	}
	if list.isMap {
		value := list.elem
		list.elem = scopeRoot{w: w, mapEntry: &value}
	}
	levelPath := chainPath(list.path, scope, chainScope)
	levels := append(slices.Clip(chain), lang.ForEachSpecLevel{
		Name: "@" + param, In: collectionIterablePath(levelPath, list.nullable, list.isMap),
	})

	innerSet := make(constraintScope, len(scope)+1)
	maps.Copy(innerSet, scope)
	splatted := list.elem
	splatted.prefix = list.path + "[*]"
	innerSet[param] = splatted

	innerChain := make(constraintScope, len(chainScope)+1)
	maps.Copy(innerChain, chainScope)
	chained := list.elem
	bindingField := ".value"
	if list.isMap {
		bindingField = ""
	}
	chained.prefix = "@" + param + bindingField
	innerChain[param] = chained

	innerEach := make(constraintScope, len(scope)+1)
	maps.Copy(innerEach, scope)
	bound := list.elem
	bound.prefix = "@each" + bindingField
	innerEach[param] = bound

	var out []lang.ConstraintSpec
	for _, c := range w.listReturnCalls(fl.Body, "ForEach body", "constraint", "pkg/constraint") {
		base, message, _ := w.peelMessage(c, innerSet)
		if w.isForEachCall(base) {
			if message != "" {
				w.addErrf("Message applies to the constraints inside ForEach, not ForEach itself")
				continue
			}
			out = append(out, w.forEachSpecsAt(
				base, innerSet, innerChain, levels, mapAncestor || list.isMap,
			)...)
			continue
		}
		if isPredicateCall(base) {
			if len(chain) > 0 {
				spec, ok := w.specFromCall(c, innerChain)
				if !ok {
					continue
				}
				spec.ForEachLevels = levels
				out = append(out, spec)
				continue
			}
			spec, ok := w.specFromCall(c, innerEach)
			if !ok {
				continue
			}
			spec.ForEach = collectionIterablePath(list.path, list.nullable, list.isMap)
			out = append(out, spec)
			continue
		}
		if list.isMap || mapAncestor {
			w.addErrf("a set constraint cannot iterate map %q; use predicates", list.path)
			continue
		}
		if list.elem.scalar {
			w.addErrf(
				"a set constraint cannot iterate %q; its elements are scalars with no fields",
				list.path)
			continue
		}
		spec, ok := w.specFromCall(c, innerSet)
		if !ok {
			continue
		}
		out = append(out, spec)
	}
	return out
}

// chainPath renders a level's iterable for the chained form. A list
// rooted at an enclosing parameter swaps that parameter's splatted
// prefix for its binding (@it.value.subs); one rooted at the receiver
// reads as written.
func chainPath(listPath string, scope, chainScope constraintScope) string {
	bestLength := 0
	path := listPath
	for name, chained := range chainScope {
		set, ok := scope[name]
		if !ok || set.prefix == chained.prefix {
			continue
		}
		if rest, ok := strings.CutPrefix(listPath, set.prefix); ok && len(set.prefix) > bestLength {
			bestLength = len(set.prefix)
			path = chained.prefix + rest
		}
	}
	return path
}

// isPredicateCall reports whether a constructor call builds a
// predicate: Must, or a When chain completed by Require, with any
// trailing Message peeled first.
func isPredicateCall(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	return sel.Sel.Name == "Must" || sel.Sel.Name == "Require"
}

type forEachListField struct {
	path     string
	nullable bool
	elem     scopeRoot
	isMap    bool
}

// listField resolves the collection argument and the scope root of its element type.
func (w *walker) listField(arg ast.Expr, scope constraintScope) (forEachListField, bool) {
	if id, ok := arg.(*ast.Ident); ok {
		entry, found := scope[id.Name]
		if !found {
			w.addErrf("ForEach list references unknown name %q", id.Name)
			return forEachListField{}, false
		}
		return w.listFieldElement(entry.source, constraintFieldRef{
			expr: entry.prefix, valueType: entry.valueType, nullable: entry.nullable,
		})
	}
	sel, ok := arg.(*ast.SelectorExpr)
	if !ok {
		w.addErrf("ForEach list must be a struct field selector, got %T", arg)
		return forEachListField{}, false
	}
	root, hops, ok := flattenSelector(sel)
	if !ok {
		w.addErrf("ForEach list must be a chain of struct fields, got %T", arg)
		return forEachListField{}, false
	}
	entry, ok := scope[root]
	if !ok {
		w.addErrf("ForEach list references unknown name %q", root)
		return forEachListField{}, false
	}
	fieldSource, ok := entry.w.fieldSourceTypeFromRoot(entry, hops)
	if !ok {
		w.addErrf("ForEach list references unknown field %q", hopNames(hops))
		return forEachListField{}, false
	}
	listRef, ok := entry.w.fieldRefFromRoot(entry, hops)
	if !ok {
		w.addErrf("ForEach list references unknown field %q", hopNames(hops))
		return forEachListField{}, false
	}
	return w.listFieldElement(fieldSource, listRef)
}

func (w *walker) listFieldElement(
	fieldSource sourceTypeRef, listRef constraintFieldRef,
) (forEachListField, bool) {
	path := listRef.expr
	if valueSource, nullable, ok := fieldSource.mapElementType(false); ok {
		valueType, valueNullable := nullableValueType(valueSource.w.typeFromAST(valueSource.expr))
		value := scopeRoot{
			w: valueSource.w, source: valueSource, valueType: valueType, nullable: valueNullable,
		}
		if cw, name, ok := valueSource.structType(); ok {
			value.w, value.typeName = cw, name
		} else {
			value.scalar = true
		}
		return forEachListField{
			path: path, nullable: listRef.nullable || nullable, elem: value, isMap: true,
		}, true
	}
	elemSource, sourceNullable, ok := fieldSource.listElementType()
	if !ok {
		w.addErrf("ForEach collection %q must be a list field or a map with string keys", path)
		return forEachListField{}, false
	}
	elemValueType, elemNullable := listElementType(listRef.valueType)
	if elemValueType.Kind == typecheck.Unknown {
		elemValueType = elemSource.w.typeFromAST(elemSource.expr).Unwrap()
	}
	elem := scopeRoot{
		w: elemSource.w, valueType: elemValueType, nullable: elemNullable, source: elemSource,
	}
	if isSourceScalar(elemSource) || (elemValueType.Kind != typecheck.Object &&
		elemValueType.Kind != typecheck.Unknown) {
		elem.scalar = true
		return forEachListField{
			path: path, nullable: listRef.nullable || sourceNullable, elem: elem,
		}, true
	}
	structWalker, elemType, ok := elemSource.structType()
	if !ok {
		w.addErrf("ForEach list %q must be a list of in-library structs or scalars", path)
		return forEachListField{}, false
	}
	elem.w = structWalker
	elem.typeName = elemType
	return forEachListField{
		path: path, nullable: listRef.nullable || sourceNullable, elem: elem,
	}, true
}

// singleParam returns a function literal's one named parameter and type.
// ok is false for any other parameter list.
func singleParam(fl *ast.FuncLit) (string, ast.Expr, bool) {
	params := fl.Type.Params
	if params == nil || len(params.List) != 1 || len(params.List[0].Names) != 1 {
		return "", nil, false
	}
	name := params.List[0].Names[0].Name
	if name == "" || name == "_" {
		return "", nil, false
	}
	return name, params.List[0].Type, true
}

func forEachIterablePath(path string, nullable bool) string {
	if nullable {
		return path + " ?? []"
	}
	return path
}

func collectionIterablePath(path string, nullable, isMap bool) string {
	if nullable && isMap {
		return path + " ?? {}"
	}
	return forEachIterablePath(path, nullable)
}

// specFromCall turns one constructor call into a constraint spec. It
// peels a trailing .Message("...") for the message, then matches the base
// constructor against the set-constraint kinds; predicate constructors
// render through predicateSpec instead. Each argument is read as a
// v.Field selector and mapped to its input name. A constructor that
// cannot be extracted warns and returns ok=false.
func (w *walker) specFromCall(
	call *ast.CallExpr, scope constraintScope,
) (lang.ConstraintSpec, bool) {
	base, message, badMessage := w.peelMessage(call, scope)
	if badMessage != nil {
		w.addWarnf("Message must be a constant string, got %s", renderExpr(badMessage))
	}
	sel, ok := base.Fun.(*ast.SelectorExpr)
	if !ok {
		w.addWarnf("a constraint must be a pkg/constraint constructor call, got %s",
			renderExpr(base))
		return lang.ConstraintSpec{}, false
	}
	// When(cond).Require(reqs...): the base call is .Require on a When call.
	if sel.Sel.Name == "Require" {
		when, ok := sel.X.(*ast.CallExpr)
		if !ok {
			w.addWarnf("a Require chain must start with constraint.When, got %s",
				renderExpr(sel.X))
			return lang.ConstraintSpec{}, false
		}
		whenStr, facts, ok := w.whenCondition(when, scope)
		if !ok {
			return lang.ConstraintSpec{}, false
		}
		return w.predicateSpec(whenStr, base.Args, message, scope.withNonNullFacts(facts))
	}
	pkg, ok := identName(sel.X)
	if !ok || w.importPathFor(pkg, sel.Pos()) != constraintPkgPath {
		w.addWarnf("a constraint must be a pkg/constraint constructor call, got %s",
			renderExpr(base))
		return lang.ConstraintSpec{}, false
	}
	// Must(reqs...) is an unconditional predicate: its when is always true.
	if sel.Sel.Name == "Must" {
		return w.predicateSpec("true", base.Args, message, scope)
	}
	kind, ok := setConstraintKinds[sel.Sel.Name]
	if !ok {
		w.addWarnf("unsupported constraint constructor %q", sel.Sel.Name)
		return lang.ConstraintSpec{}, false
	}
	fields := make([]string, 0, len(base.Args))
	for _, arg := range base.Args {
		field, ok := w.selectorField(arg, scope)
		if !ok {
			return lang.ConstraintSpec{}, false
		}
		fields = append(fields, field)
	}
	return lang.ConstraintSpec{Kind: kind, Fields: fields, Message: message}, true
}

// whenCondition reads the cond from a constraint.When(cond) call and
// renders it to a unobin expression string with non-null facts.
func (w *walker) whenCondition(
	when *ast.CallExpr, scope constraintScope,
) (string, map[string]bool, bool) {
	sel, ok := when.Fun.(*ast.SelectorExpr)
	if !ok {
		w.addWarnf("a Require chain must start with constraint.When, got %s", renderExpr(when))
		return "", nil, false
	}
	pkg, ok := identName(sel.X)
	if !ok || w.importPathFor(pkg, sel.Pos()) != constraintPkgPath || sel.Sel.Name != "When" {
		w.addWarnf("a Require chain must start with constraint.When, got %s", renderExpr(when))
		return "", nil, false
	}
	if len(when.Args) != 1 {
		w.addWarnf("When takes exactly one condition")
		return "", nil, false
	}
	cond, ok := w.condString(when.Args[0], scope)
	if !ok {
		return "", nil, false
	}
	return cond, w.nonNullFactsFromCond(when.Args[0], scope), true
}

func (w *walker) nonNullFactsFromCond(arg ast.Expr, scope constraintScope) map[string]bool {
	call, ok := arg.(*ast.CallExpr)
	if !ok {
		return nil
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	pkg, ok := identName(sel.X)
	if !ok || w.importPathFor(pkg, sel.Pos()) != constraintPkgPath {
		return nil
	}
	switch sel.Sel.Name {
	case "Present":
		return w.nonNullFactsFromPresent(call, scope)
	case "All":
		facts := map[string]bool{}
		for _, arg := range call.Args {
			maps.Copy(facts, w.nonNullFactsFromCond(arg, scope))
		}
		return facts
	case "Not":
		if len(call.Args) != 1 {
			return nil
		}
		return w.nonNullFactsFromNegatedCond(call.Args[0], scope)
	}
	return nil
}

func (w *walker) nonNullFactsFromNegatedCond(arg ast.Expr, scope constraintScope) map[string]bool {
	call, ok := arg.(*ast.CallExpr)
	if !ok {
		return nil
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	pkg, ok := identName(sel.X)
	if !ok || w.importPathFor(pkg, sel.Pos()) != constraintPkgPath || sel.Sel.Name != "Absent" {
		return nil
	}
	return w.nonNullFactsFromPresent(call, scope)
}

func (w *walker) nonNullFactsFromPresent(
	call *ast.CallExpr, scope constraintScope,
) map[string]bool {
	if len(call.Args) != 1 {
		return nil
	}
	field, ok := w.operand(call.Args[0], scope)
	if !ok {
		return nil
	}
	return map[string]bool{field.expr: true}
}

// predicateSpec builds a predicate spec from a rendered when-expression
// string and the require conditions. Requirements join with && since every
// one must hold. The when and require stay as source strings; a check
// parses them with lang.ParseSpecs.
func (w *walker) predicateSpec(
	whenStr string, reqArgs []ast.Expr, message string, scope constraintScope,
) (lang.ConstraintSpec, bool) {
	reqs := make([]string, 0, len(reqArgs))
	for _, r := range reqArgs {
		s, ok := w.condString(r, scope)
		if !ok {
			return lang.ConstraintSpec{}, false
		}
		reqs = append(reqs, s)
	}
	if len(reqs) == 0 {
		w.addWarnf("a predicate needs at least one condition")
		return lang.ConstraintSpec{}, false
	}
	return lang.ConstraintSpec{
		Kind:    "predicate",
		When:    whenStr,
		Require: strings.Join(reqs, " && "),
		Message: message,
	}, true
}

// condString renders one condition builder call into a parenthesized
// unobin expression. Nested All/Any/Not recurse. An unrecognized or
// malformed call warns and returns ok=false.
func (w *walker) condString(arg ast.Expr, scope constraintScope) (string, bool) {
	call, ok := arg.(*ast.CallExpr)
	if !ok {
		w.addWarnf("a condition must be a pkg/constraint condition call, got %s",
			renderExpr(arg))
		return "", false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		w.addWarnf("a condition must be a pkg/constraint condition call, got %s",
			renderExpr(arg))
		return "", false
	}
	pkg, ok := identName(sel.X)
	if !ok || w.importPathFor(pkg, sel.Pos()) != constraintPkgPath {
		w.addWarnf("a condition must be a pkg/constraint condition call, got %s",
			renderExpr(arg))
		return "", false
	}
	switch sel.Sel.Name {
	case "Equals":
		return w.compareCond(call, "==", scope)
	case "NotEquals":
		return w.compareCond(call, "!=", scope)
	case "AtLeast":
		return w.orderedCond(call, ">=", scope)
	case "Above":
		return w.orderedCond(call, ">", scope)
	case "Below":
		return w.orderedCond(call, "<", scope)
	case "AtMost":
		return w.orderedCond(call, "<=", scope)
	case "Expr":
		return w.expressionCondition(call, scope)
	case "HasKey", "HasItem", "IsUnique":
		ref, ok := w.coreOperand(call, operandCalls[sel.Sel.Name], scope)
		return ref.expr, ok
	case "IsMatch":
		return w.formatCond(call, "is-match", scope)
	case "IsFormat":
		return w.formatCond(call, "is-format", scope)
	case "IsTrue":
		return w.boolCond(call, "true", scope)
	case "IsFalse":
		return w.boolCond(call, "false", scope)
	case "Present":
		return w.nullCond(call, "!=", scope)
	case "Absent":
		return w.nullCond(call, "==", scope)
	case "OneOf":
		return w.oneOfCond(call, scope)
	case "NotEmpty":
		return w.notEmptyCond(call, scope)
	case "MinItems":
		return w.itemsCond(call, ">=", scope)
	case "MaxItems":
		return w.itemsCond(call, "<=", scope)
	case "All":
		return w.joinCond(call, "&&", scope)
	case "Any":
		return w.joinCond(call, "||", scope)
	case "Not":
		return w.notCond(call, scope)
	}
	w.addWarnf("unsupported condition %q", sel.Sel.Name)
	return "", false
}

func (w *walker) formatCond(
	call *ast.CallExpr, name string, scope constraintScope,
) (string, bool) {
	if len(call.Args) != 2 {
		w.addErrf("%s requires 2 arguments", condName(call))
		return "", false
	}
	field, ok := w.operand(call.Args[0], scope)
	if !ok {
		w.addErrf("%s requires a string expression as its first argument", condName(call))
		return "", false
	}
	if field.valueType.Kind != typecheck.String && field.valueType.Kind != typecheck.Null {
		w.addErrf("%s requires a string field, got %s", condName(call), field.valueType)
		return "", false
	}
	param, ok := w.constraintString(call.Args[1], scope)
	if !ok {
		w.addErrf("%s requires a constant string expression", condName(call))
		return "", false
	}
	if name == "is-match" {
		if _, err := regexp.Compile(param); err != nil {
			w.addErrf("IsMatch regular expression: %v", err)
			return "", false
		}
	} else if _, ok := lang.StringFormat(param); !ok {
		w.addErrf("IsFormat: unknown format %q", param)
		return "", false
	}
	return "(@core." + name + "(" + field.expr + ", " + lang.Render(param) + "))", true
}

func (w *walker) compareCond(
	call *ast.CallExpr, op string, scope constraintScope,
) (string, bool) {
	if len(call.Args) != 2 {
		w.addWarnf("%s takes a field and a value", condName(call))
		return "", false
	}
	field, ok := w.valueString(call.Args[0], scope)
	if !ok {
		return "", false
	}
	val, ok := w.valueString(call.Args[1], scope)
	if !ok {
		return "", false
	}
	return "(" + field + " " + op + " " + val + ")", true
}

// orderedCond renders a numeric comparison (>=, >, <, <=). A null operand
// makes the condition pass, since null has no order; only field operands
// can be null, so each contributes a null guard.
func (w *walker) orderedCond(
	call *ast.CallExpr, op string, scope constraintScope,
) (string, bool) {
	if len(call.Args) != 2 {
		w.addWarnf("%s takes a field and a value", condName(call))
		return "", false
	}
	field, ok := w.operand(call.Args[0], scope)
	if !ok {
		return "", false
	}
	valRef, ok := w.operand(call.Args[1], scope)
	if !ok {
		return "", false
	}
	val := valRef.expr
	guards := []string{}
	if field.nullable {
		guards = append(guards, field.expr+" == null")
	}
	if valRef.nullable {
		guards = append(guards, val+" == null")
	}
	check := field.expr + " " + op + " " + val
	if len(guards) == 0 {
		return "(" + check + ")", true
	}
	return "(" + strings.Join(guards, " || ") + " || " + check + ")", true
}

func (w *walker) boolCond(call *ast.CallExpr, lit string, scope constraintScope) (string, bool) {
	if len(call.Args) != 1 {
		w.addWarnf("%s takes one field", condName(call))
		return "", false
	}
	field, ok := w.valueString(call.Args[0], scope)
	if !ok {
		return "", false
	}
	return "(" + field + " == " + lit + ")", true
}

func (w *walker) nullCond(call *ast.CallExpr, op string, scope constraintScope) (string, bool) {
	if len(call.Args) != 1 {
		w.addWarnf("%s takes one field", condName(call))
		return "", false
	}
	field, ok := w.operand(call.Args[0], scope)
	if !ok {
		return "", false
	}
	if !field.nullable {
		if op == "!=" {
			return "true", true
		}
		return "false", true
	}
	return "(" + field.expr + " " + op + " null)", true
}

func (w *walker) oneOfCond(call *ast.CallExpr, scope constraintScope) (string, bool) {
	if len(call.Args) < 2 {
		w.addWarnf("OneOf needs a field and at least one value")
		return "", false
	}
	field, ok := w.valueString(call.Args[0], scope)
	if !ok {
		return "", false
	}
	parts := make([]string, 0, len(call.Args)-1)
	for _, va := range call.Args[1:] {
		val, ok := w.valueString(va, scope)
		if !ok {
			return "", false
		}
		parts = append(parts, field+" == "+val)
	}
	return "(" + strings.Join(parts, " || ") + ")", true
}

// notEmptyCond renders NotEmpty: the field must be set and hold at
// least one element, so an explicitly empty list fails.
func (w *walker) notEmptyCond(call *ast.CallExpr, scope constraintScope) (string, bool) {
	if len(call.Args) != 1 {
		w.addWarnf("NotEmpty takes one field")
		return "", false
	}
	field, ok := w.operand(call.Args[0], scope)
	if !ok {
		return "", false
	}
	operand := lengthOperand(field)
	check := "(@core.length(" + operand + ") >= 1)"
	if !field.nullable || operand != field.expr {
		return check, true
	}
	return "((" + field.expr + " != null) && " + check + ")", true
}

func lengthOperand(field constraintFieldRef) string {
	if !field.nullable {
		return field.expr
	}
	switch field.valueType.Kind {
	case typecheck.List:
		return field.expr + " ?? []"
	case typecheck.Map:
		return field.expr + " ?? {}"
	case typecheck.String:
		return field.expr + " ?? ''"
	}
	return field.expr
}

// itemsCond renders MinItems (>=) and MaxItems (<=). A null field
// passes, since presence is Present's job. The count must be an integer constant.
func (w *walker) itemsCond(call *ast.CallExpr, op string, scope constraintScope) (string, bool) {
	if len(call.Args) != 2 {
		w.addWarnf("%s takes a field and a whole-number constant", condName(call))
		return "", false
	}
	field, ok := w.operand(call.Args[0], scope)
	if !ok {
		return "", false
	}
	n, ok := w.constantOperand(call.Args[1], scope)
	if !ok || n.valueType.Kind != typecheck.Integer {
		w.addWarnf("%s takes a field and a whole-number constant", condName(call))
		return "", false
	}
	operand := field.expr
	if op == "<=" {
		operand = lengthOperand(field)
	}
	check := "@core.length(" + operand + ") " + op + " " + n.expr
	if !field.nullable || operand != field.expr {
		return "(" + check + ")", true
	}
	return "(" + field.expr + " == null || " + check + ")", true
}

func (w *walker) joinCond(call *ast.CallExpr, op string, scope constraintScope) (string, bool) {
	if len(call.Args) == 0 {
		w.addWarnf("%s needs at least one condition", condName(call))
		return "", false
	}
	parts := make([]string, 0, len(call.Args))
	for _, a := range call.Args {
		s, ok := w.condString(a, scope)
		if !ok {
			return "", false
		}
		parts = append(parts, s)
	}
	return "(" + strings.Join(parts, " "+op+" ") + ")", true
}

func (w *walker) notCond(call *ast.CallExpr, scope constraintScope) (string, bool) {
	if len(call.Args) != 1 {
		w.addWarnf("Not takes one condition")
		return "", false
	}
	s, ok := w.condString(call.Args[0], scope)
	if !ok {
		return "", false
	}
	return "!" + s, true
}

// valueString renders a comparison operand: a v.Field selector becomes a
// input reference, and a literal becomes its unobin form. Anything else,
// a named constant or a conversion included, has no value in the
// source, so it warns and returns ok=false.
func (w *walker) valueString(arg ast.Expr, scope constraintScope) (string, bool) {
	if value, ok := w.operand(arg, scope); ok {
		return value.expr, true
	}
	w.addWarnf("a condition value must be a literal or a field, got %s", renderExpr(arg))
	return "", false
}

func (w *walker) peelMessage(
	call *ast.CallExpr, scope constraintScope,
) (inner *ast.CallExpr, msg string, bad ast.Expr) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Message" {
		return call, "", nil
	}
	inner, ok = sel.X.(*ast.CallExpr)
	if !ok {
		return call, "", nil
	}
	if len(call.Args) != 1 {
		return inner, "", call
	}
	if s, ok := w.constraintString(call.Args[0], scope); ok {
		return inner, s, nil
	}
	return inner, "", call.Args[0]
}

// selectorField reads a v.Field argument and returns the field's input
// reference (input.code.inline), the one spelling a constraint uses for a
// field whether it sits in a fields list or a predicate. The selector's
// root identifier must be in scope; the hops walk from its type into
// nested struct types, joining each hop's kebab name with a dot under
// the root's prefix. A non-selector argument, an out-of-scope root, or
// a chain naming a field that does not exist records an error and
// returns ok=false.
func (w *walker) selectorField(arg ast.Expr, scope constraintScope) (string, bool) {
	field, ok := w.selectorFieldRef(arg, scope)
	if !ok {
		return "", false
	}
	return field.expr, true
}

type constraintFieldRef struct {
	expr      string
	valueType typecheck.Type
	nullable  bool
}

func (w *walker) selectorFieldRef(
	arg ast.Expr, scope constraintScope,
) (constraintFieldRef, bool) {
	if id, ok := arg.(*ast.Ident); ok {
		if entry, found := scope[id.Name]; found && entry.scalar {
			valueType, valueNullable := nullableValueType(entry.valueType)
			nullable := entry.nullable || valueNullable
			if entry.nonNull[entry.prefix] {
				nullable = false
			}
			return constraintFieldRef{
				expr: entry.prefix, valueType: valueType, nullable: nullable,
			}, true
		}
	}
	sel, ok := arg.(*ast.SelectorExpr)
	if !ok {
		w.addErrf("constraint field must be a struct field selector, got %T", arg)
		return constraintFieldRef{}, false
	}
	root, hops, ok := flattenSelector(sel)
	if !ok {
		w.addErrf("constraint field must be a chain of struct fields, got %T", arg)
		return constraintFieldRef{}, false
	}
	entry, ok := scope[root]
	if !ok {
		w.addErrf("constraint references unknown name %q", root)
		return constraintFieldRef{}, false
	}
	field, ok := entry.w.fieldRefFromRoot(entry, hops)
	if !ok {
		w.addErrf("constraint references unknown field %q", hopNames(hops))
		return constraintFieldRef{}, false
	}
	return field, true
}

func nullableValueType(t typecheck.Type) (typecheck.Type, bool) {
	if t.Kind == typecheck.Optional {
		return t.Unwrap(), true
	}
	return t, false
}

func (w *walker) valueFieldRef(
	arg ast.Expr, scope constraintScope,
) (constraintFieldRef, bool) {
	switch v := arg.(type) {
	case *ast.SelectorExpr:
		return w.selectorFieldRef(v, scope)
	case *ast.Ident:
		if entry, found := scope[v.Name]; found && entry.scalar {
			return w.selectorFieldRef(v, scope)
		}
	}
	return constraintFieldRef{}, false
}

// hopNames joins the Go field names of a selector chain for an error
// message, indexes left out.
func hopNames(hops []selectorHop) string {
	names := make([]string, 0, len(hops))
	for _, hop := range hops {
		names = append(names, hop.name)
	}
	return strings.Join(names, ".")
}

// addErrf records a formatted extraction error when the walker is
// collecting them.
func (w *walker) addErrf(format string, args ...any) {
	if w.errs != nil {
		*w.errs = append(*w.errs, fmt.Errorf(format, args...))
	}
}

// addWarnf records a formatted extraction warning, prefixed with the
// subject under extraction, when the walker is collecting them. A
// warning marks a rule the library's source declares but the schema
// will not enforce, so a library's tests can assert there are none.
func (w *walker) addWarnf(format string, args ...any) {
	if w.warns == nil {
		return
	}
	msg := fmt.Sprintf(format, args...)
	if w.subject != "" {
		msg = w.subject + ": " + msg
	}
	*w.warns = append(*w.warns, msg)
}

// condName returns the constructor name of a condition call for a
// diagnostic, or "condition" when the call has no selector form.
func condName(call *ast.CallExpr) string {
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
		return sel.Sel.Name
	}
	return "condition"
}

// renderExpr prints an expression as source for a diagnostic.
func renderExpr(e ast.Expr) string {
	var b strings.Builder
	if err := printer.Fprint(&b, token.NewFileSet(), e); err != nil {
		return fmt.Sprintf("%T", e)
	}
	return b.String()
}

// selectorHop is one field selection in a constraint selector chain,
// with any whole-number indexes applied to it, so the Listeners[0] of
// v.Listeners[0].Cert is {name: "Listeners", indexes: [0]}.
type selectorHop struct {
	name    string
	indexes []int
}

// flattenSelector unwinds a selector chain such as v.Code.Inline into
// its root identifier and the field hops in source order ("v",
// [Code, Inline]). A hop may be indexed by whole-number literals
// (v.Listeners[0].Cert). ok is false for anything that is not an
// ident-rooted chain of field selections, an index on the root
// included.
func flattenSelector(sel *ast.SelectorExpr) (string, []selectorHop, bool) {
	hops := []selectorHop{{name: sel.Sel.Name}}
	var pending []int
	for cur := sel.X; ; {
		switch x := cur.(type) {
		case *ast.Ident:
			if len(pending) > 0 {
				return "", nil, false
			}
			slices.Reverse(hops)
			return x.Name, hops, true
		case *ast.SelectorExpr:
			slices.Reverse(pending)
			hops = append(hops, selectorHop{name: x.Sel.Name, indexes: pending})
			pending = nil
			cur = x.X
		case *ast.IndexExpr:
			n, ok := intLiteral(x.Index)
			if !ok {
				return "", nil, false
			}
			pending = append(pending, n)
			cur = x.X
		default:
			return "", nil, false
		}
	}
}

// intLiteral reads an index expression as a whole-number literal.
func intLiteral(e ast.Expr) (int, bool) {
	bl, ok := e.(*ast.BasicLit)
	if !ok || bl.Kind != token.INT {
		return 0, false
	}
	n, err := strconv.Atoi(bl.Value)
	if err != nil {
		return 0, false
	}
	return n, true
}

func (w *walker) fieldSourceTypeFromRoot(
	root scopeRoot, hops []selectorHop,
) (sourceTypeRef, bool) {
	if root.mapEntry != nil {
		child, ok := mapEntryFieldRoot(root, hops[0])
		if !ok {
			return sourceTypeRef{}, false
		}
		if len(hops) == 1 {
			return child.source, true
		}
		return child.w.fieldSourceTypeFromRoot(child, hops[1:])
	}
	cw, typeName := root.w, root.typeName
	var ref sourceTypeRef
	for i, hop := range hops {
		ft := fieldTypeByGoName(fieldStruct(cw.files, typeName), hop.name)
		if ft == nil {
			return sourceTypeRef{}, false
		}
		ref = sourceTypeRef{w: cw, expr: ft}
		for range hop.indexes {
			elem, _, ok := ref.listElementType()
			if !ok {
				return sourceTypeRef{}, false
			}
			ref = elem
		}
		if i == len(hops)-1 {
			return ref, true
		}
		var ok bool
		cw, typeName, ok = ref.structType()
		if !ok {
			return sourceTypeRef{}, false
		}
	}
	return ref, true
}

func (ref sourceTypeRef) listElementType() (sourceTypeRef, bool, bool) {
	return ref.listElementTypeWithNullable(false)
}

func (ref sourceTypeRef) mapEntryValueType() (sourceTypeRef, bool) {
	return ref.mapEntryValueTypeSeen(map[string]bool{})
}

func (ref sourceTypeRef) mapEntryValueTypeSeen(seen map[string]bool) (sourceTypeRef, bool) {
	switch t := ref.expr.(type) {
	case *ast.ParenExpr:
		return (sourceTypeRef{w: ref.w, expr: t.X}).mapEntryValueTypeSeen(seen)
	case *ast.Ident:
		key := ref.w.importPath + "." + t.Name
		if seen[key] {
			return sourceTypeRef{}, false
		}
		seen[key] = true
		spec := findTypeSpec(ref.w.files, t.Name)
		if spec != nil && spec.Assign != token.NoPos {
			return (sourceTypeRef{w: ref.w, expr: spec.Type}).mapEntryValueTypeSeen(seen)
		}
	case *ast.SelectorExpr:
		if sub, ok := ref.selectorWalker(t); ok {
			return (sourceTypeRef{w: sub, expr: ast.NewIdent(t.Sel.Name)}).
				mapEntryValueTypeSeen(seen)
		}
	case *ast.IndexExpr:
		sel, ok := t.X.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "MapEntry" {
			return sourceTypeRef{}, false
		}
		pkg, ok := identName(sel.X)
		if ok && ref.w.importPathFor(pkg, sel.Pos()) == constraintPkgPath {
			return sourceTypeRef{w: ref.w, expr: t.Index}, true
		}
	}
	return sourceTypeRef{}, false
}

func mapEntryFieldRoot(root scopeRoot, hop selectorHop) (scopeRoot, bool) {
	var child scopeRoot
	switch hop.name {
	case "Key":
		child = scopeRoot{
			w: root.w, prefix: root.prefix + ".key", scalar: true,
			valueType: typecheck.TString(), source: sourceTypeRef{w: root.w, expr: ast.NewIdent("string")},
		}
	case "Value":
		child = *root.mapEntry
		child.prefix = root.prefix + ".value"
	default:
		return scopeRoot{}, false
	}
	if hop.name == "Key" && root.mapKeyPrefix != "" {
		child.prefix = root.mapKeyPrefix
	}
	if hop.name == "Value" && root.mapValuePrefix != "" {
		child.prefix = root.mapValuePrefix
	}
	child.nonNull = root.nonNull
	if len(hop.indexes) > 0 {
		var ok bool
		child.valueType, ok = typeAfterSelectorHop(child.valueType, hop.indexes, &child.nullable)
		if !ok {
			return scopeRoot{}, false
		}
		for _, idx := range hop.indexes {
			source, _, ok := child.source.listElementType()
			if !ok {
				return scopeRoot{}, false
			}
			child.source = source
			child.prefix += "[" + strconv.Itoa(idx) + "]"
		}
		if cw, name, ok := child.source.structType(); ok {
			child.w, child.typeName, child.scalar = cw, name, false
		} else {
			child.scalar = true
		}
	}
	if root.nonNull[child.prefix] {
		child.nullable = false
	}
	return child, true
}

func (ref sourceTypeRef) mapElementType(nullable bool) (sourceTypeRef, bool, bool) {
	return ref.mapElementTypeSeen(nullable, map[string]bool{})
}

func (ref sourceTypeRef) mapElementTypeSeen(
	nullable bool, seen map[string]bool,
) (sourceTypeRef, bool, bool) {
	switch t := ref.expr.(type) {
	case *ast.ParenExpr:
		return (sourceTypeRef{w: ref.w, expr: t.X}).mapElementTypeSeen(nullable, seen)
	case *ast.StarExpr:
		return (sourceTypeRef{w: ref.w, expr: t.X}).mapElementTypeSeen(true, seen)
	case *ast.MapType:
		keyType := ref.w.typeFromAST(t.Key)
		if keyType.Kind != typecheck.String {
			return sourceTypeRef{}, false, false
		}
		return sourceTypeRef{w: ref.w, expr: t.Value}, nullable, true
	case *ast.Ident:
		key := ref.w.importPath + "." + t.Name
		if seen[key] {
			return sourceTypeRef{}, false, false
		}
		seen[key] = true
		spec := findTypeSpec(ref.w.files, t.Name)
		if spec != nil {
			return (sourceTypeRef{w: ref.w, expr: spec.Type}).mapElementTypeSeen(nullable, seen)
		}
	case *ast.SelectorExpr:
		if sub, ok := ref.selectorWalker(t); ok {
			return (sourceTypeRef{w: sub, expr: ast.NewIdent(t.Sel.Name)}).
				mapElementTypeSeen(nullable, seen)
		}
	}
	return sourceTypeRef{}, false, false
}

func (ref sourceTypeRef) listElementTypeWithNullable(
	nullable bool,
) (sourceTypeRef, bool, bool) {
	return ref.listElementTypeSeen(nullable, map[string]bool{})
}

func (ref sourceTypeRef) listElementTypeSeen(
	nullable bool, seen map[string]bool,
) (sourceTypeRef, bool, bool) {
	switch t := ref.expr.(type) {
	case *ast.ParenExpr:
		return sourceTypeRef{w: ref.w, expr: t.X}.listElementTypeSeen(nullable, seen)
	case *ast.StarExpr:
		return sourceTypeRef{w: ref.w, expr: t.X}.listElementTypeSeen(true, seen)
	case *ast.ArrayType:
		return sourceTypeRef{w: ref.w, expr: t.Elt}, nullable, true
	case *ast.Ident:
		key := ref.w.importPath + "." + t.Name
		if seen[key] {
			return sourceTypeRef{}, false, false
		}
		seen[key] = true
		spec := findTypeSpec(ref.w.files, t.Name)
		if spec == nil {
			return sourceTypeRef{}, false, false
		}
		return sourceTypeRef{w: ref.w, expr: spec.Type}.
			listElementTypeSeen(nullable, seen)
	case *ast.SelectorExpr:
		sub, ok := ref.selectorWalker(t)
		if !ok {
			return sourceTypeRef{}, false, false
		}
		return sourceTypeRef{w: sub, expr: ast.NewIdent(t.Sel.Name)}.
			listElementTypeSeen(nullable, seen)
	}
	return sourceTypeRef{}, false, false
}

func (ref sourceTypeRef) structType() (*walker, string, bool) {
	return ref.structTypeSeen(map[string]bool{})
}

func (ref sourceTypeRef) structTypeSeen(seen map[string]bool) (*walker, string, bool) {
	switch t := ref.expr.(type) {
	case *ast.ParenExpr:
		return sourceTypeRef{w: ref.w, expr: t.X}.structTypeSeen(seen)
	case *ast.StarExpr:
		return sourceTypeRef{w: ref.w, expr: t.X}.structTypeSeen(seen)
	case *ast.Ident:
		if _, ok := primitiveFromName(t.Name); ok {
			return nil, "", false
		}
		key := ref.w.importPath + "." + t.Name
		if seen[key] {
			return nil, "", false
		}
		seen[key] = true
		spec := findTypeSpec(ref.w.files, t.Name)
		if spec == nil {
			return nil, "", false
		}
		if spec.Assign != token.NoPos {
			return sourceTypeRef{w: ref.w, expr: spec.Type}.structTypeSeen(seen)
		}
		if _, ok := spec.Type.(*ast.StructType); ok {
			return ref.w, t.Name, true
		}
	case *ast.SelectorExpr:
		sub, ok := ref.selectorWalker(t)
		if !ok {
			return nil, "", false
		}
		return sourceTypeRef{w: sub, expr: ast.NewIdent(t.Sel.Name)}.structTypeSeen(seen)
	}
	return nil, "", false
}

func (ref sourceTypeRef) selectorWalker(sel *ast.SelectorExpr) (*walker, bool) {
	pkg, ok := identName(sel.X)
	if !ok {
		return nil, false
	}
	importPath := ref.w.importPathFor(pkg, sel.Pos())
	if importPath == "" {
		return nil, false
	}
	sub := ref.w.sub(importPath)
	if sub == nil {
		return nil, false
	}
	return sub, true
}

func isSourceScalar(ref sourceTypeRef) bool {
	return isSourceScalarSeen(ref, map[string]bool{})
}

func isSourceScalarSeen(ref sourceTypeRef, seen map[string]bool) bool {
	switch t := ref.expr.(type) {
	case *ast.ParenExpr:
		return isSourceScalarSeen(sourceTypeRef{w: ref.w, expr: t.X}, seen)
	case *ast.StarExpr:
		return isSourceScalarSeen(sourceTypeRef{w: ref.w, expr: t.X}, seen)
	case *ast.Ident:
		if _, ok := primitiveFromName(t.Name); ok {
			return true
		}
		key := ref.w.importPath + "." + t.Name
		if seen[key] {
			return false
		}
		seen[key] = true
		spec := findTypeSpec(ref.w.files, t.Name)
		return spec != nil && spec.Assign != token.NoPos &&
			isSourceScalarSeen(sourceTypeRef{w: ref.w, expr: spec.Type}, seen)
	case *ast.SelectorExpr:
		sub, ok := ref.selectorWalker(t)
		return ok && isSourceScalarSeen(sourceTypeRef{w: sub, expr: ast.NewIdent(t.Sel.Name)}, seen)
	}
	return false
}

func sameSourceType(a, b sourceTypeRef) bool {
	ak, aok := sourceTypeKey(a)
	bk, bok := sourceTypeKey(b)
	return aok && bok && ak == bk
}

func sourceTypeKey(ref sourceTypeRef) (string, bool) {
	return sourceTypeKeySeen(ref, map[string]bool{})
}

func sourceTypeKeySeen(ref sourceTypeRef, seen map[string]bool) (string, bool) {
	switch t := ref.expr.(type) {
	case *ast.ParenExpr:
		return sourceTypeKeySeen(sourceTypeRef{w: ref.w, expr: t.X}, seen)
	case *ast.StarExpr:
		key, ok := sourceTypeKeySeen(sourceTypeRef{w: ref.w, expr: t.X}, seen)
		return "*" + key, ok
	case *ast.ArrayType:
		key, ok := sourceTypeKeySeen(sourceTypeRef{w: ref.w, expr: t.Elt}, seen)
		return "[]" + key, ok
	case *ast.MapType:
		key, keyOK := sourceTypeKeySeen(sourceTypeRef{w: ref.w, expr: t.Key}, seen)
		val, valOK := sourceTypeKeySeen(sourceTypeRef{w: ref.w, expr: t.Value}, seen)
		return "map[" + key + "]" + val, keyOK && valOK
	case *ast.InterfaceType:
		if t.Methods == nil || len(t.Methods.List) == 0 {
			return "builtin:any", true
		}
	case *ast.Ident:
		if _, ok := primitiveFromName(t.Name); ok {
			return "builtin:" + t.Name, true
		}
		spec := findTypeSpec(ref.w.files, t.Name)
		if spec == nil {
			return "", false
		}
		if spec.Assign != token.NoPos {
			key := ref.w.importPath + "." + t.Name
			if seen[key] {
				return "", false
			}
			seen[key] = true
			return sourceTypeKeySeen(sourceTypeRef{w: ref.w, expr: spec.Type}, seen)
		}
		return "named:" + ref.w.importPath + ":" + t.Name, true
	case *ast.SelectorExpr:
		pkg, ok := identName(t.X)
		if !ok {
			return "", false
		}
		importPath := ref.w.importPathFor(pkg, t.Pos())
		if importPath == "" {
			return "", false
		}
		sub := ref.w.sub(importPath)
		if sub != nil {
			spec := findTypeSpec(sub.files, t.Sel.Name)
			if spec != nil && spec.Assign != token.NoPos {
				key := sub.importPath + "." + t.Sel.Name
				if seen[key] {
					return "", false
				}
				seen[key] = true
				return sourceTypeKeySeen(sourceTypeRef{w: sub, expr: spec.Type}, seen)
			}
		}
		return "named:" + importPath + ":" + t.Sel.Name, true
	}
	return "", false
}

func (w *walker) fieldRefFromRoot(
	root scopeRoot, hops []selectorHop,
) (constraintFieldRef, bool) {
	if root.mapEntry != nil {
		child, ok := mapEntryFieldRoot(root, hops[0])
		if !ok {
			return constraintFieldRef{}, false
		}
		if len(hops) == 1 {
			return constraintFieldRef{
				expr: child.prefix, valueType: child.valueType, nullable: child.nullable,
			}, true
		}
		return child.w.fieldRefFromRoot(child, hops[1:])
	}
	cw, typeName := root.w, root.typeName
	parts := make([]string, 0, len(hops))
	nullable := root.nullable
	valueType := root.valueType
	for i, hop := range hops {
		st := fieldStruct(cw.files, typeName)
		if st != nil && st.Fields != nil {
			for _, field := range st.Fields.List {
				for _, name := range field.Names {
					if name.Name == hop.name && fieldUBTag(field.Tag).Remain {
						w.addErrf("remainder storage field %q cannot be selected", hop.name)
						return constraintFieldRef{}, false
					}
				}
			}
		}
		kebab, ok := cw.fieldKebabByGoName(typeName)[hop.name]
		if !ok {
			return constraintFieldRef{}, false
		}
		ft := fieldTypeByGoName(fieldStruct(cw.files, typeName), hop.name)
		if ft == nil {
			return constraintFieldRef{}, false
		}
		valueType, ok = typeAfterSelectorHop(cw.typeFromAST(ft), hop.indexes, &nullable)
		if !ok {
			valueType = typecheck.TUnknown()
		}
		for _, idx := range hop.indexes {
			kebab += "[" + strconv.Itoa(idx) + "]"
		}
		parts = append(parts, kebab)
		if i == len(hops)-1 {
			break
		}
		cw, typeName, ok = cw.nestedStruct(typeName, hop)
		if !ok {
			return constraintFieldRef{}, false
		}
	}
	expr := root.prefix + "." + strings.Join(parts, ".")
	if root.nonNull[expr] {
		nullable = false
	}
	return constraintFieldRef{
		expr: expr, valueType: valueType,
		nullable: nullable,
	}, true
}

func fieldStruct(files []*ast.File, typeName string) *ast.StructType {
	spec := findTypeSpec(files, typeName)
	if spec == nil {
		return nil
	}
	st, _ := spec.Type.(*ast.StructType)
	return st
}

func typeAfterSelectorHop(
	t typecheck.Type, indexes []int, nullable *bool,
) (typecheck.Type, bool) {
	if t.Kind == typecheck.Optional {
		*nullable = true
		t = t.Unwrap()
	}
	if len(indexes) > 0 {
		*nullable = true
	}
	for range indexes {
		if t.Kind == typecheck.Optional {
			*nullable = true
			t = t.Unwrap()
		}
		if t.Kind != typecheck.List || t.Elem == nil {
			return typecheck.TUnknown(), false
		}
		t = *t.Elem
		if t.Kind == typecheck.Optional {
			*nullable = true
			t = t.Unwrap()
		}
	}
	return t, true
}

func listElementType(t typecheck.Type) (typecheck.Type, bool) {
	t = t.Unwrap()
	if t.Kind != typecheck.List || t.Elem == nil {
		return typecheck.TUnknown(), false
	}
	return nullableValueType(*t.Elem)
}

// fieldPath walks the field hops from a scope root's type, mapping each
// Go name to its kebab name and descending into the nested struct type
// for the next hop, and returns the dotted input path (code.inline,
// listeners[0].cert). ok is false when a hop names no field, or a
// non-final hop does not reach a struct.
func (w *walker) fieldPath(rootType string, hops []selectorHop) (string, bool) {
	cw, typeName := w, rootType
	parts := make([]string, 0, len(hops))
	for i, hop := range hops {
		kebab, ok := cw.fieldKebabByGoName(typeName)[hop.name]
		if !ok {
			return "", false
		}
		for _, idx := range hop.indexes {
			kebab += "[" + strconv.Itoa(idx) + "]"
		}
		parts = append(parts, kebab)
		if i == len(hops)-1 {
			break
		}
		cw, typeName, ok = cw.nestedStruct(typeName, hop)
		if !ok {
			return "", false
		}
	}
	return strings.Join(parts, "."), true
}

// nestedStruct resolves the struct type a hop descends into, following
// a pointer and a subpackage selector the way the schema walk does, and
// stepping into a list's element type once per index on the hop. The
// returned walker is positioned at the package the struct lives in. ok
// is false when the hop does not reach an in-library struct.
func (w *walker) nestedStruct(typeName string, hop selectorHop) (*walker, string, bool) {
	spec := findTypeSpec(w.files, typeName)
	if spec == nil {
		return nil, "", false
	}
	st, ok := spec.Type.(*ast.StructType)
	if !ok {
		return nil, "", false
	}
	ft := fieldTypeByGoName(st, hop.name)
	if ft == nil {
		return nil, "", false
	}
	for range hop.indexes {
		if star, ok := ft.(*ast.StarExpr); ok {
			ft = star.X
		}
		arr, ok := ft.(*ast.ArrayType)
		if !ok {
			return nil, "", false
		}
		ft = arr.Elt
	}
	return (sourceTypeRef{w: w, expr: ft}).structType()
}

// fieldTypeByGoName returns the AST type of the struct field with the
// given Go name, or nil when no such field is declared.
func fieldTypeByGoName(st *ast.StructType, goName string) ast.Expr {
	if st == nil || st.Fields == nil {
		return nil
	}
	for _, fld := range st.Fields.List {
		for _, n := range fld.Names {
			if n.Name == goName {
				return fld.Type
			}
		}
	}
	return nil
}
