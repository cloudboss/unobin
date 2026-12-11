package factorycli

import (
	"fmt"
	"os"
	"strings"

	"github.com/cloudboss/unobin/internal/cmdout"
	"github.com/cloudboss/unobin/pkg/diagnostic"
	"github.com/cloudboss/unobin/pkg/filechange"
	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
	"github.com/spf13/cobra"
)

func newPinCmd(info Info) *cobra.Command {
	var (
		configPath              string
		versionOverride         string
		contentRevisionOverride string
	)
	cmd := &cobra.Command{
		Use:   "pin",
		Short: "Add this binary's identity to a stack file",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			format, collector, err := beginCommandResult(cmd, info)
			if err != nil {
				return err
			}
			return doPinWithFormat(
				cmd, info, configPath, versionOverride, contentRevisionOverride,
				format, collector.Diagnostics(),
			)
		},
	}
	ownStartupCheck(cmd)
	addStandardFormatFlag(cmd)
	cmd.Flags().StringVarP(&configPath, "config", "c", "",
		"Path to the stack file to pin into.")
	cmd.Flags().StringVar(&versionOverride, "version", "",
		"Pin this version instead of the binary's own.")
	cmd.Flags().StringVar(&contentRevisionOverride, "content-revision", "",
		"Pin this content-revision instead of the binary's own.")
	return cmd
}

func doPin(
	cmd *cobra.Command, info Info, configPath, versionOverride, contentRevisionOverride string,
) error {
	return doPinWithFormat(
		cmd, info, configPath, versionOverride, contentRevisionOverride,
		cmdout.FormatText, nil,
	)
}

func doPinWithFormat(
	cmd *cobra.Command,
	info Info,
	configPath string,
	versionOverride string,
	contentRevisionOverride string,
	format cmdout.Format,
	diagnostics []diagnostic.Diagnostic,
) error {
	fail := func(err error) error {
		return commandResultFailure(cmd, format, diagnostics, err)
	}
	if configPath == "" {
		return fail(fmt.Errorf("--config is required"))
	}
	version := versionOverride
	if version == "" {
		version = info.FactoryVersion
	}
	revision := contentRevisionOverride
	if revision == "" {
		revision = info.ContentRevision
	}
	if version == "" || revision == "" {
		return fail(fmt.Errorf(
			"this binary has no embedded version or content-revision; " +
				"pass --version and --content-revision to pin another binary's identity"))
	}
	src, err := os.ReadFile(configPath)
	if err != nil {
		return fail(err)
	}
	updated, action, err := pinFile(src, info.LibraryPath, version, revision)
	if err != nil {
		return fail(diagnostic.Context(fmt.Sprintf("stack file %s", configPath), err))
	}
	content := updated
	if action != pinActionAlreadyPinned {
		content, err = lang.Canonicalize(configPath, updated)
		if err != nil {
			return fail(err)
		}
	}
	change, err := filechange.WriteFile(configPath, content, 0o644)
	if err != nil {
		if change.Action != "" {
			err = cmdout.WithFiles(err, []filechange.Change{change})
		}
		return fail(err)
	}
	if format.Machine() {
		stack, err := stackName(configPath)
		if err != nil {
			return fail(err)
		}
		result, err := buildPinResult(
			info, stack, action, change, diagnostics,
		)
		if err != nil {
			return fail(err)
		}
		return cmdout.WriteDocument(cmd.OutOrStdout(), format, result)
	}
	if action == pinActionAlreadyPinned {
		fmt.Fprintf(cmd.ErrOrStderr(),
			"%s already pins %s (content-revision %s).\n", configPath, version, revision)
		return nil
	}
	fmt.Fprintf(cmd.ErrOrStderr(),
		"Pinned %s (content-revision %s) in %s (%s).\n", version, revision, configPath, action)
	return nil
}

// pinFile is the pure splice. It returns the updated source bytes plus a
// short human-readable action describing what changed; the returned
// action is pinActionAlreadyPinned when the entry was already present
// and the source bytes are unchanged.
func pinFile(src []byte, libraryPath, version, revision string) ([]byte, string, error) {
	f, err := lang.ParseSource("stack.ub", src)
	if err != nil {
		return nil, "", err
	}
	if stackField := findField(f.Body, "stack"); stackField != nil {
		return pinSourceStackFile(src, f, stackField, libraryPath, version, revision)
	}
	return nil, "", fmt.Errorf("stack file must declare stack")
}

func pinSourceStackFile(
	src []byte,
	f *lang.File,
	stackField *lang.Field,
	libraryPath string,
	version string,
	revision string,
) ([]byte, string, error) {
	sf, serrs := syntax.LowerFile(f)
	if serrs.Len() > 0 {
		return nil, "", serrs.Err()
	}
	if sf.Kind != syntax.FileStack {
		return nil, "", fmt.Errorf("`stack:` must be the only top-level declaration")
	}
	if verrs := syntax.ValidateFile(sf); verrs.Len() > 0 {
		return nil, "", verrs.Err()
	}
	stackObj, ok := stackField.Value.(*lang.ObjectLit)
	if !ok {
		return nil, "", fmt.Errorf("`stack:` must be an object")
	}
	factoryField := findField(stackObj, "factory")
	if factoryField == nil {
		out, err := prependIntoBlock(src, stackObj,
			renderFactoryBlock(libraryPath, version, revision), "stack block")
		if err != nil {
			return nil, "", err
		}
		return out, pinActionAddedFactoryBlock, nil
	}
	return pinFactoryField(src, factoryField, libraryPath, version, revision)
}

func pinFactoryField(
	src []byte,
	factoryField *lang.Field,
	libraryPath string,
	version string,
	revision string,
) ([]byte, string, error) {
	factoryObj, ok := factoryField.Value.(*lang.ObjectLit)
	if !ok {
		return nil, "", fmt.Errorf("`factory:` must be an object")
	}
	pinField := findField(factoryObj, "pin")
	if pinField == nil {
		out, err := spliceIntoBlock(src, factoryObj,
			renderPinBlock(libraryPath, version, revision), "factory block")
		if err != nil {
			return nil, "", err
		}
		return out, pinActionAddedPin, nil
	}
	pinObj, ok := pinField.Value.(*lang.ObjectLit)
	if !ok {
		return nil, "", fmt.Errorf("`factory.pin:` must be an object")
	}
	if mp := findField(pinObj, "library-path"); mp != nil {
		existing, ok := mp.Value.(*lang.StringLit)
		if !ok {
			return nil, "", fmt.Errorf("`factory.pin.library-path` must be a string")
		}
		if libraryPath != "" && existing.Value != libraryPath {
			return nil, "", fmt.Errorf(
				"factory.pin.library-path %q does not match this binary %q",
				existing.Value, libraryPath)
		}
	}
	svField := findField(pinObj, "supported-versions")
	if svField == nil {
		return fillPinBlock(src, pinObj, libraryPath, version, revision)
	}
	svArr, ok := svField.Value.(*lang.ArrayLit)
	if !ok {
		return nil, "", fmt.Errorf("`factory.pin.supported-versions` must be a list")
	}
	for _, el := range svArr.Elements {
		if entryMatches(el, version, revision) {
			return src, pinActionAlreadyPinned, nil
		}
	}
	return appendVersionEntry(src, svArr, version, revision)
}

// fillPinBlock inserts the missing `supported-versions:` (and
// `library-path:` if the binary has one and the block does not declare
// it) into an existing `factory.pin:` block.
func fillPinBlock(
	src []byte, pinObj *lang.ObjectLit, libraryPath, version, revision string,
) ([]byte, string, error) {
	var b strings.Builder
	if libraryPath != "" && findField(pinObj, "library-path") == nil {
		fmt.Fprintf(&b, "library-path: %s\n", lang.Render(libraryPath))
	}
	fmt.Fprintf(&b, "supported-versions: [\n{ version: %s, content-revision: %s },\n]\n",
		lang.Render(version), lang.Render(revision))
	out, err := spliceIntoBlock(src, pinObj, b.String(), "pin block")
	if err != nil {
		return nil, "", err
	}
	return out, pinActionAddedSupportedVersions, nil
}

// spliceIntoBlock inserts body on a new line after the object
// literal's last content byte (the opening brace when the block is
// empty). The result is parseable, not pretty: splice output reaches
// disk through WriteCanonical, so the formatter owns indentation and
// alignment, and the body's own line breaks are what keep its blocks
// expanded. Inserting after the content rather than before the closing
// brace avoids leaving a blank line, which the formatter would keep.
// closeName names the block in the error when the closing brace cannot
// be found.
func spliceIntoBlock(src []byte, obj *lang.ObjectLit, body, closeName string) ([]byte, error) {
	openIdx := obj.S.Start.Offset
	closeIdx := findMatchingClose(src, openIdx)
	if closeIdx < 0 {
		return nil, fmt.Errorf("could not locate closing `}` of %s", closeName)
	}
	prev := closeIdx - 1
	for prev > openIdx && isBlank(src[prev]) {
		prev--
	}
	return spliceBefore(src, prev+1, "\n"+strings.TrimSuffix(body, "\n")), nil
}

func prependIntoBlock(src []byte, obj *lang.ObjectLit, body, closeName string) ([]byte, error) {
	openIdx := obj.S.Start.Offset
	if findMatchingClose(src, openIdx) < 0 {
		return nil, fmt.Errorf("could not locate closing `}` of %s", closeName)
	}
	return spliceBefore(src, openIdx+1, "\n"+strings.TrimSuffix(body, "\n")+"\n"), nil
}

func isBlank(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n'
}

// appendVersionEntry adds one entry to an existing supported-versions
// list, giving the preceding entry the comma the array grammar needs
// when its source text lacks one. The entry goes on its own new line
// directly after the last content byte, so an empty list comes out
// author-expanded and no blank line is left for the formatter to keep.
func appendVersionEntry(
	src []byte, svArr *lang.ArrayLit, version, revision string,
) ([]byte, string, error) {
	openIdx := svArr.S.Start.Offset
	closeIdx := findMatchingClose(src, openIdx)
	if closeIdx < 0 {
		return nil, "", fmt.Errorf("could not locate closing `]` of supported-versions")
	}
	prev := closeIdx - 1
	for prev > openIdx && isBlank(src[prev]) {
		prev--
	}
	lastCode := lastNonCommentByte(src, openIdx, closeIdx)
	entry := fmt.Sprintf("\n{ version: %s, content-revision: %s },",
		lang.Render(version), lang.Render(revision))
	if lastCode > openIdx && src[lastCode] != ',' {
		// Insert the missing comma on the last code token before any trailing
		// comment so the comma is not swallowed by a `#` comment.
		out := make([]byte, 0, len(src)+1+len(entry))
		out = append(out, src[:lastCode+1]...)
		out = append(out, ',')
		out = append(out, src[lastCode+1:prev+1]...)
		out = append(out, entry...)
		out = append(out, src[prev+1:]...)
		return out, pinActionAppendedEntry, nil
	}
	return spliceBefore(src, prev+1, entry), pinActionAppendedEntry, nil
}

// lastNonCommentByte returns the index of the last non-blank byte inside
// src[openIdx+1:closeIdx] that is outside `#` line comments, or openIdx
// when no such byte exists.
func lastNonCommentByte(src []byte, openIdx, closeIdx int) int {
	last := openIdx
	for i := openIdx + 1; i < closeIdx; {
		switch src[i] {
		case ' ', '\t', '\r', '\n':
			i++
		case '#':
			for i < closeIdx && src[i] != '\n' {
				i++
			}
		case '\'':
			end := scanUBStringEnd(src, i, closeIdx)
			last = end - 1
			i = end
		default:
			last = i
			i++
		}
	}
	return last
}

// entryMatches reports whether el is an object literal whose `version`
// and `content-revision` string fields equal the given values.
func entryMatches(el lang.Expr, version, revision string) bool {
	obj, ok := el.(*lang.ObjectLit)
	if !ok {
		return false
	}
	var gotVersion, gotRevision string
	for _, fld := range obj.Fields {
		if fld.Key.Kind != lang.FieldIdent {
			continue
		}
		s, ok := fld.Value.(*lang.StringLit)
		if !ok {
			continue
		}
		switch fld.Key.Name {
		case "version":
			gotVersion = s.Value
		case "content-revision":
			gotRevision = s.Value
		}
	}
	return gotVersion == version && gotRevision == revision
}

// spliceBefore inserts text at idx.
func spliceBefore(src []byte, idx int, text string) []byte {
	out := make([]byte, 0, len(src)+len(text))
	out = append(out, src[:idx]...)
	out = append(out, text...)
	out = append(out, src[idx:]...)
	return out
}

const (
	pinActionAddedFactoryBlock      = "added factory block"
	pinActionAddedPin               = "added pin block"
	pinActionAddedSupportedVersions = "added supported-versions"
	pinActionAppendedEntry          = "appended entry"
	pinActionAlreadyPinned          = "already pinned"
)

// findField returns the field with the given identifier key from an
// ObjectLit, or nil when the field is not present.
func findField(obj *lang.ObjectLit, name string) *lang.Field {
	if obj == nil {
		return nil
	}
	for _, fld := range obj.Fields {
		if fld.Key.Kind == lang.FieldIdent && fld.Key.Name == name {
			return fld
		}
	}
	return nil
}

// findMatchingClose returns the index of the delimiter that closes the
// `{` or `[` at openIdx. It skips single-quoted strings, triple-quoted
// strings, and `#` line comments so delimiters inside those tokens do
// not affect the depth count. Returns -1 if no match is found.
func findMatchingClose(src []byte, openIdx int) int {
	if openIdx < 0 || openIdx >= len(src) {
		return -1
	}
	open := src[openIdx]
	var closeCh byte
	switch open {
	case '{':
		closeCh = '}'
	case '[':
		closeCh = ']'
	default:
		return -1
	}
	depth := 1
	i := openIdx + 1
	for i < len(src) {
		switch src[i] {
		case '\'':
			i = scanUBStringEnd(src, i, len(src))
			continue
		case '#':
			for i < len(src) && src[i] != '\n' {
				i++
			}
			continue
		case open:
			depth++
		case closeCh:
			depth--
			if depth == 0 {
				return i
			}
		}
		i++
	}
	return -1
}

func scanUBStringEnd(src []byte, start, limit int) int {
	if start+2 < limit && src[start+1] == '\'' && src[start+2] == '\'' {
		for i := start + 3; i+2 < limit; i++ {
			if src[i] == '\'' && src[i+1] == '\'' && src[i+2] == '\'' {
				if i+3 >= limit || src[i+3] != '\'' {
					return i + 3
				}
			}
		}
		return limit
	}
	i := start + 1
	for i < limit && src[i] != '\'' {
		if src[i] == '\\' && i+1 < limit {
			i += 2
			continue
		}
		i++
	}
	if i < limit {
		return i + 1
	}
	return limit
}

// renderPinBlock returns the `pin:` sub-block as a draft for the
// formatter: line breaks mark the blocks that stay expanded, and
// indentation is left to Canonicalize.
func renderPinBlock(libraryPath, version, revision string) string {
	var b strings.Builder
	b.WriteString("pin: {\n")
	if libraryPath != "" {
		fmt.Fprintf(&b, "library-path: %s\n", lang.Render(libraryPath))
	}
	fmt.Fprintf(&b, "supported-versions: [\n{ version: %s, content-revision: %s },\n]\n",
		lang.Render(version), lang.Render(revision))
	b.WriteString("}\n")
	return b.String()
}

// renderFactoryBlock returns a draft `factory:` block with its pin
// sub-block, in the same formatter-bound form as renderPinBlock.
func renderFactoryBlock(libraryPath, version, revision string) string {
	return "factory: {\n" + renderPinBlock(libraryPath, version, revision) + "}\n"
}
