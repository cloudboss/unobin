package lsp

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/cloudboss/unobin/pkg/check"
	"github.com/cloudboss/unobin/pkg/deps"
	"github.com/cloudboss/unobin/pkg/lang/parse"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
	"github.com/cloudboss/unobin/pkg/lsp/protocol"
	"github.com/cloudboss/unobin/pkg/resolve"
	"github.com/cloudboss/unobin/pkg/runtime"
	"github.com/cloudboss/unobin/pkg/sourcecheck"
)

// DiagnosticsForText parses and validates UB source text into LSP diagnostics.
func DiagnosticsForText(path string, text string) []protocol.Diagnostic {
	return DiagnosticsForTextWithProjects(path, text, nil)
}

// DiagnosticsForTextWithProjects adds no-fetch semantic checks when project data is available.
func DiagnosticsForTextWithProjects(
	path string,
	text string,
	projects *ProjectCache,
) []protocol.Diagnostic {
	file, err := syntax.ParseSource(path, []byte(text))
	if err != nil {
		return diagnosticsForParseFailureWithPath(path, text, nil, err)
	}
	return diagnosticsForFile(path, text, file, projects)
}

func diagnosticsForFile(
	path string,
	text string,
	file *syntax.File,
	projects *ProjectCache,
) []protocol.Diagnostic {
	if errs := syntax.ValidateFile(file); errs.Len() > 0 {
		return diagnosticsForErrorWithPath(path, text, nil, errs)
	}
	switch file.Kind {
	case syntax.FileFactory:
		if file.Factory == nil {
			return nil
		}
		return diagnosticsForFactoryBody(path, text, file.Factory.Body, projects)
	case syntax.FileLibrary:
		return diagnosticsForLibraryFile(path, text, file.Library, projects)
	default:
		return nil
	}
}

func diagnosticsForFactoryBody(
	path string,
	text string,
	body syntax.FactoryBody,
	projects *ProjectCache,
) []protocol.Diagnostic {
	opts, ok, err := diagnosticSourceCheckOptions(path, projects)
	if err != nil {
		return diagnosticsForErrorWithPath(path, text, nil, err)
	}
	if !ok {
		return diagnosticsForOpaqueReferences(path, text, body)
	}
	_, err = sourcecheck.CheckFactoryBody(body, opts)
	if err != nil {
		return diagnosticsForErrorWithPath(path, text, nil, err)
	}
	return nil
}

func diagnosticsForLibraryFile(
	path string,
	text string,
	library *syntax.LibraryFile,
	projects *ProjectCache,
) []protocol.Diagnostic {
	if library == nil {
		return nil
	}
	opts, ok, err := diagnosticSourceCheckOptions(path, projects)
	if err != nil {
		return diagnosticsForErrorWithPath(path, text, nil, err)
	}
	if !ok {
		opts = diagnosticLooseLibraryOptions(path, library, projects)
	}
	if err := sourcecheck.CheckLibraryFile(library, opts); err != nil {
		return diagnosticsForErrorWithPath(path, text, nil, err)
	}
	return nil
}

func diagnosticsForOpaqueReferences(
	path string,
	text string,
	body syntax.FactoryBody,
) []protocol.Diagnostic {
	checker := check.NewSyntax(body, opaqueImportedLibraries(body), nil, "")
	if errs := checker.References(nil); errs.Len() > 0 {
		return diagnosticsForErrorWithPath(path, text, nil, errs)
	}
	return nil
}

func diagnosticSourceCheckOptions(
	path string,
	projects *ProjectCache,
) (sourcecheck.Options, bool, error) {
	if projects == nil {
		return sourcecheck.Options{}, false, nil
	}
	project, err := projects.ProjectForPath(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return sourcecheck.Options{}, false, nil
		}
		return sourcecheck.Options{}, false, err
	}
	versions, err := diagnosticProjectVersions(project)
	if err != nil {
		return sourcecheck.Options{}, false, err
	}
	resolver := *project.Resolver
	resolver.projects, resolver.importer = projects, path
	source := resolver.editorSource(diagnosticProjectSource(path, project.Root))
	return sourcecheck.Options{
		ProjectDir:     project.Root,
		Source:         source,
		RootSourceFile: diagnosticProjectSourceFile(path, project.Root),
		Resolver:       &resolver,
		Versions:       versions,
		SchemaCache:    diagnosticSchemaCache(project),
		Mode:           sourcecheck.ModeNoFetch,
	}, true, nil
}

func diagnosticProjectVersions(project *Project) (map[string]string, error) {
	versions := map[string]string{}
	if project.ProjectLock != nil {
		lockVersions, err := project.ProjectLock.RepoVersions()
		if err != nil {
			return nil, err
		}
		versions = lockVersions
	}
	if project.DepsProject != nil {
		for dep := range project.DepsProject.Replace {
			versions[dep.String()] = deps.ReplacementSentinel
		}
	}
	return versions, nil
}

func diagnosticSchemaCache(project *Project) *sourcecheck.SchemaCache {
	return sourcecheck.NewSchemaCacheWithReaders(
		func(sourcePath string) (*runtime.LibrarySchema, []string, error) {
			schema, _, warnings, err := project.GoIndex.Read(sourcePath)
			return schema, warnings, err
		},
		func(sourcePath string) (*runtime.LibrarySchema, []string, error) {
			schema, _, warnings, err := project.GoIndex.ReadLibraryConfiguration(sourcePath)
			return schema, warnings, err
		},
		project.GoModuleRoots...,
	)
}

func diagnosticLooseLibraryOptions(
	path string,
	library *syntax.LibraryFile,
	projects *ProjectCache,
) sourcecheck.Options {
	dir := filepath.Dir(path)
	resolver := NewImportResolver(dir, nil, nil, nil)
	resolver.projects, resolver.importer = projects, path
	return sourcecheck.Options{
		ProjectDir:     dir,
		Source:         resolver.editorSource(diagnosticProjectSource(path, dir)),
		RootSourceFile: diagnosticProjectSourceFile(path, dir),
		Resolver:       resolver,
		Versions:       diagnosticLibraryVersions(library),
		Mode:           sourcecheck.ModeNoFetch,
	}
}

func diagnosticLibraryVersions(library *syntax.LibraryFile) map[string]string {
	versions := map[string]string{}
	for _, export := range library.Exports {
		refs, _ := resolve.ExtractSyntaxBodyImports(export.Body)
		for _, ref := range refs {
			remote, ok := ref.(*resolve.RemoteImport)
			if !ok {
				continue
			}
			versions[remoteImportVersionKey(remote)] = deps.ReplacementSentinel
		}
	}
	return versions
}

func remoteImportVersionKey(remote *resolve.RemoteImport) string {
	if remote.Subdir == "" {
		return remote.URL
	}
	return remote.URL + "//" + remote.Subdir
}

func diagnosticSource(path string) *resolve.Source {
	dir := filepath.Dir(path)
	return &resolve.Source{FS: os.DirFS(dir), Path: dir}
}

func diagnosticProjectSource(path, projectDir string) *resolve.Source {
	source := diagnosticSource(path)
	relativeDir, ok := diagnosticProjectRelative(projectDir, filepath.Dir(path))
	if !ok {
		return source
	}
	if relativeDir == "." {
		relativeDir = ""
	}
	source.ProjectFS = os.DirFS(projectDir)
	source.ProjectPath = projectDir
	source.PackageSubdir = filepath.ToSlash(relativeDir)
	return source
}

func diagnosticProjectSourceFile(path, projectDir string) syntax.SourceFileSpec {
	spec := syntax.SourceFileSpec{
		PackageRelPath: filepath.ToSlash(filepath.Base(path)),
	}
	if relative, ok := diagnosticProjectRelative(projectDir, path); ok {
		spec.ProjectRelPath = filepath.ToSlash(relative)
	}
	return spec
}

func diagnosticProjectRelative(projectDir, path string) (string, bool) {
	if projectDir == "" {
		return "", false
	}
	relative, err := filepath.Rel(projectDir, path)
	if err != nil || relative == ".." ||
		strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", false
	}
	return relative, true
}

func diagnosticLibraries(
	path string,
	body syntax.FactoryBody,
	projects *ProjectCache,
) (map[string]*runtime.Library, error) {
	libs := opaqueImportedLibraries(body)
	if projects == nil {
		return libs, nil
	}
	project, err := projects.ProjectForPath(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return libs, nil
		}
		return nil, err
	}
	for _, imp := range body.Imports {
		if imp.Ref == nil {
			continue
		}
		ref, err := resolve.ParseImportRef(imp.Ref.Value)
		if err != nil {
			return nil, err
		}
		source, ok, err := project.Resolver.ResolveNoFetch(ref)
		if err != nil {
			return nil, err
		}
		if !ok || source == nil || !resolve.IsGoLibrary(source) {
			continue
		}
		project.EnsureGoModuleRoot(source)
		schema, _, _, err := project.GoIndex.Read(source.Path)
		if err != nil {
			return nil, err
		}
		libs[imp.Alias.Name] = &runtime.Library{Schema: schema}
	}
	return libs, nil
}

func opaqueImportedLibraries(body syntax.FactoryBody) map[string]*runtime.Library {
	libs := make(map[string]*runtime.Library, len(body.Imports))
	for _, imp := range body.Imports {
		libs[imp.Alias.Name] = &runtime.Library{}
	}
	return libs
}

// DiagnosticsForError converts UB parser and syntax errors to LSP diagnostics.
func DiagnosticsForError(text string, err error) []protocol.Diagnostic {
	return diagnosticsForErrorWithPath("", text, nil, err)
}

func diagnosticsForErrorWithPath(
	docPath string,
	text string,
	lines []LineInfo,
	err error,
) []protocol.Diagnostic {
	if err == nil {
		return nil
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		var out []protocol.Diagnostic
		for _, sub := range joined.Unwrap() {
			if sub == nil {
				continue
			}
			if len(lines) == 0 && hasParseError(sub) {
				lines = buildLineInfo(text)
			}
			out = append(out, diagnosticsForErrorWithPath(docPath, text, lines, sub)...)
		}
		return out
	}
	if list, ok := errors.AsType[*parse.ErrorList](err); ok {
		if len(lines) == 0 {
			lines = buildLineInfo(text)
		}
		out := make([]protocol.Diagnostic, 0, list.Len())
		for _, parseErr := range list.Errors() {
			out = append(out, diagnosticFromParseError(docPath, text, lines, parseErr))
		}
		return out
	}
	if parseErr, ok := errors.AsType[*parse.Error](err); ok {
		if len(lines) == 0 {
			lines = buildLineInfo(text)
		}
		return []protocol.Diagnostic{diagnosticFromParseError(docPath, text, lines, parseErr)}
	}
	return []protocol.Diagnostic{{
		Range:    protocol.Range{},
		Severity: protocol.DiagnosticSeverityError,
		Source:   "unobin",
		Message:  err.Error(),
	}}
}

func hasParseError(err error) bool {
	if _, ok := errors.AsType[*parse.ErrorList](err); ok {
		return true
	}
	_, ok := errors.AsType[*parse.Error](err)
	return ok
}

func diagnosticsForParseFailureWithPath(
	docPath string,
	text string,
	lines []LineInfo,
	err error,
) []protocol.Diagnostic {
	if hasParseError(err) {
		return diagnosticsForErrorWithPath(docPath, text, lines, err)
	}
	return []protocol.Diagnostic{{
		Range:    protocol.Range{},
		Severity: protocol.DiagnosticSeverityError,
		Source:   "unobin",
		Message:  "parse: " + err.Error(),
	}}
}

func diagnosticFromParseError(
	docPath string,
	text string,
	lines []LineInfo,
	err *parse.Error,
) protocol.Diagnostic {
	if !sameDiagnosticPath(docPath, err.Pos.File) {
		msg := diagnosticMessage(err)
		if err.Pos.File != "" {
			msg = err.Pos.File + ": " + msg
		}
		return protocol.Diagnostic{
			Range:    protocol.Range{},
			Severity: diagnosticSeverity(err.Kind),
			Source:   "unobin",
			Message:  msg,
		}
	}
	pos := offsetToLSPWithLines(text, lines, err.Pos.Offset)
	return protocol.Diagnostic{
		Range: protocol.Range{
			Start: pos,
			End:   pos,
		},
		Severity: diagnosticSeverity(err.Kind),
		Source:   "unobin",
		Message:  diagnosticMessage(err),
	}
}

func sameDiagnosticPath(docPath, errFile string) bool {
	if docPath == "" || errFile == "" {
		return true
	}
	if filepath.Clean(docPath) == filepath.Clean(errFile) {
		return true
	}
	docAbs, err1 := filepath.Abs(docPath)
	errAbs, err2 := filepath.Abs(errFile)
	return err1 == nil && err2 == nil && docAbs == errAbs
}

func diagnosticSeverity(kind parse.ErrorKind) protocol.DiagnosticSeverity {
	switch kind {
	case parse.ErrParse, parse.ErrLex, parse.ErrSchema, parse.ErrType, parse.ErrResolve:
		return protocol.DiagnosticSeverityError
	default:
		return protocol.DiagnosticSeverityError
	}
}

func diagnosticMessage(err *parse.Error) string {
	message := err.Kind.String() + ": " + err.Msg
	if err.Hint != "" {
		message += "\n  hint: " + err.Hint
	}
	return message
}
