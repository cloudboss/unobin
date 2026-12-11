package sourcecheck

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"time"

	"github.com/cloudboss/unobin/pkg/diagnostic"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
	"github.com/cloudboss/unobin/pkg/program"
	"github.com/cloudboss/unobin/pkg/resolve"
	"github.com/cloudboss/unobin/pkg/runtime"
)

// Mode controls whether remote imports may be fetched.
type Mode int

const (
	// ModeFetch uses the resolver normally.
	ModeFetch Mode = iota
	// ModeNoFetch treats uncached remote imports as opaque libraries.
	ModeNoFetch
)

// Options configures source checks.
type Options struct {
	ProjectDir     string
	Source         *resolve.Source
	RootSourceFile syntax.SourceFileSpec
	Resolver       resolve.Resolver
	Versions       map[string]string
	SchemaCache    *SchemaCache
	Reporter       diagnostic.Reporter
	Mode           Mode
}

// Result is the source-check result for a factory or composite body.
type Result struct {
	Libraries            map[string]*runtime.Library
	LibraryConfigSchemas map[string]runtime.LibraryConfigSchema
	DAG                  *runtime.DAG
}

// CheckFactoryBody resolves imports and runs compile-time checks for body.
func CheckFactoryBody(body syntax.FactoryBody, opts Options) (*Result, error) {
	analysis, err := AnalyzeFactoryBody(body, opts)
	if err != nil {
		return nil, err
	}
	return &Result{
		Libraries:            analysis.Imports.Libraries,
		LibraryConfigSchemas: analysis.Imports.LibraryConfigSchemas,
		DAG:                  analysis.DAG,
	}, nil
}

// CheckUBLibrary checks every exported composite body in source.
func CheckUBLibrary(source *resolve.Source, opts Options) error {
	lib, err := resolve.ParseUBLibrarySource(source)
	if err != nil {
		return err
	}
	checkOpts := opts
	checkOpts.Source = source
	if checkOpts.ProjectDir == "" && source != nil {
		checkOpts.ProjectDir = source.Path
	}
	return checkCompositeEntries(lib.CompositeEntries(), checkOpts)
}

// CheckLibraryFile checks every exported composite body in file.
func CheckLibraryFile(file *syntax.LibraryFile, opts Options) error {
	if file == nil {
		return errors.New("sourcecheck: library file is nil")
	}
	entries := make([]resolve.CompositeEntry, 0, len(file.Exports))
	for _, export := range file.Exports {
		entries = append(entries, resolve.CompositeEntry{
			Kind:       string(export.Kind),
			Name:       export.Name.Name,
			SyntaxBody: export.Body,
			SourceFile: opts.RootSourceFile,
		})
	}
	return checkCompositeEntries(entries, opts)
}

func checkCompositeEntries(entries []resolve.CompositeEntry, opts Options) error {
	var violations []error
	for _, entry := range entries {
		violations = append(violations,
			resolve.ValidateSyntaxCompositeBody(entry.Kind, entry.Name, entry.SyntaxBody)...)
	}
	if len(violations) > 0 {
		return errors.Join(violations...)
	}

	var bodyErrs []error
	for _, entry := range entries {
		entryOpts := opts
		entryOpts.RootSourceFile = entry.SourceFile
		_, err := CheckFactoryBody(entry.SyntaxBody, entryOpts)
		if err != nil {
			bodyErrs = append(bodyErrs,
				diagnostic.Context(
					fmt.Sprintf("%s composite %q", entry.Kind, entry.Name), err,
				))
		}
	}
	return errors.Join(bodyErrs...)
}

func analyzeFactoryImports(
	body syntax.FactoryBody,
	refs map[string]resolve.ImportRef,
	opts Options,
) (*program.Imports, error) {
	return AnalyzeProgram(refs, ImportAnalysisOptions{
		ProjectDir:     opts.ProjectDir,
		Source:         opts.Source,
		Resolver:       opts.Resolver,
		Versions:       opts.Versions,
		SchemaCache:    opts.SchemaCache,
		Reporter:       opts.Reporter,
		Mode:           opts.Mode,
		Body:           &body,
		RootSourceFile: opts.RootSourceFile,
	})
}

func reportSchemaWarnings(reporter diagnostic.Reporter, alias string, warnings []string) {
	for _, warning := range warnings {
		diagnostic.Report(reporter, diagnostic.Diagnostic{
			Code:     "unobin.schema.extraction",
			Severity: diagnostic.SeverityWarning,
			Message:  fmt.Sprintf("import '%s': %s", alias, warning),
		})
	}
}

type noFetchResolver struct {
	wrapped resolve.Resolver
}

type noFetchSourceResolver interface {
	ResolveNoFetch(resolve.ImportRef) (*resolve.Source, bool, error)
}

func (r noFetchResolver) Resolve(ref resolve.ImportRef) (*resolve.Source, error) {
	if noFetch, ok := r.wrapped.(noFetchSourceResolver); ok {
		source, found, err := noFetch.ResolveNoFetch(ref)
		if err != nil {
			return nil, err
		}
		if found {
			return source, nil
		}
		if _, remote := ref.(*resolve.RemoteImport); remote {
			return opaqueSource(), nil
		}
	}
	return r.wrapped.Resolve(ref)
}

func (r noFetchResolver) ResolveFrom(
	ref resolve.ImportRef,
	parent *resolve.Source,
) (*resolve.Source, error) {
	if local, ok := ref.(*resolve.LocalImport); ok && parent != nil {
		return resolve.ResolveLocalSource(local, parent)
	}
	if _, remote := ref.(*resolve.RemoteImport); remote {
		return r.Resolve(ref)
	}
	if contextResolver, ok := r.wrapped.(resolve.ContextResolver); ok {
		return contextResolver.ResolveFrom(ref, parent)
	}
	return r.Resolve(ref)
}

func opaqueSource() *resolve.Source {
	return &resolve.Source{FS: opaqueGoFS{}}
}

type opaqueGoFS struct{}

var opaqueGoFileBody = []byte("package opaque\n")

func (opaqueGoFS) Open(name string) (fs.File, error) {
	switch name {
	case ".":
		return &opaqueDir{entries: []fs.DirEntry{opaqueFileInfo{}}}, nil
	case "library.go":
		return &opaqueFile{Reader: bytes.NewReader(opaqueGoFileBody)}, nil
	default:
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
}

func (opaqueGoFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if name != "." {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrNotExist}
	}
	return []fs.DirEntry{opaqueFileInfo{}}, nil
}

func (opaqueGoFS) ReadFile(name string) ([]byte, error) {
	if name != "library.go" {
		return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrNotExist}
	}
	return append([]byte(nil), opaqueGoFileBody...), nil
}

type opaqueDir struct {
	entries []fs.DirEntry
	offset  int
}

func (d *opaqueDir) Stat() (fs.FileInfo, error) { return opaqueDirInfo{}, nil }
func (d *opaqueDir) Read([]byte) (int, error)   { return 0, io.EOF }
func (d *opaqueDir) Close() error               { return nil }

func (d *opaqueDir) ReadDir(n int) ([]fs.DirEntry, error) {
	if n <= 0 {
		out := d.entries[d.offset:]
		d.offset = len(d.entries)
		return out, nil
	}
	if d.offset >= len(d.entries) {
		return nil, io.EOF
	}
	end := min(d.offset+n, len(d.entries))
	out := d.entries[d.offset:end]
	d.offset = end
	return out, nil
}

type opaqueFile struct {
	*bytes.Reader
}

func (f *opaqueFile) Stat() (fs.FileInfo, error) { return opaqueFileInfo{}, nil }
func (f *opaqueFile) Close() error               { return nil }

type opaqueDirInfo struct{}

func (opaqueDirInfo) Name() string       { return "." }
func (opaqueDirInfo) Size() int64        { return 0 }
func (opaqueDirInfo) Mode() fs.FileMode  { return fs.ModeDir | 0o555 }
func (opaqueDirInfo) ModTime() time.Time { return time.Time{} }
func (opaqueDirInfo) IsDir() bool        { return true }
func (opaqueDirInfo) Sys() any           { return nil }

type opaqueFileInfo struct{}

func (opaqueFileInfo) Name() string               { return "library.go" }
func (opaqueFileInfo) Size() int64                { return int64(len(opaqueGoFileBody)) }
func (opaqueFileInfo) Mode() fs.FileMode          { return 0o444 }
func (opaqueFileInfo) Type() fs.FileMode          { return 0 }
func (opaqueFileInfo) ModTime() time.Time         { return time.Time{} }
func (opaqueFileInfo) IsDir() bool                { return false }
func (opaqueFileInfo) Sys() any                   { return nil }
func (i opaqueFileInfo) Info() (fs.FileInfo, error) { return i, nil }
