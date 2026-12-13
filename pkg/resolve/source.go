package resolve

import (
	"io/fs"
	pathpkg "path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
)

// IsUBSourceName reports whether name is a non-hidden .ub file name.
func IsUBSourceName(name string) bool {
	base := pathpkg.Base(cleanSourceName(name))
	return strings.HasSuffix(base, ".ub") && !strings.HasPrefix(base, ".")
}

// HasHiddenPathSegment reports whether any slash-separated segment of p
// starts with a dot other than "." or "..".
func HasHiddenPathSegment(p string) bool {
	for seg := range strings.SplitSeq(filepath.ToSlash(p), "/") {
		if len(seg) > 1 && seg[0] == '.' && seg != ".." {
			return true
		}
	}
	return false
}

// ListUBSourceFiles returns sorted non-hidden .ub file names in fsys.
func ListUBSourceFiles(fsys fs.FS) ([]string, error) {
	matches, err := fs.Glob(fsys, "*.ub")
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(matches))
	for _, name := range matches {
		if !IsUBSourceName(name) {
			continue
		}
		out = append(out, name)
	}
	slices.Sort(out)
	return out, nil
}

// Source is the file tree of a resolved import, rooted at the imported
// package directory. For remote imports, Commit records the resolved git
// commit. Path is the on-disk package directory the dev CLI uses for
// compile-time inspection of Go-library source. LocalPath retains the local
// import path used for stable generated names and source locations.
type Source struct {
	FS        fs.FS
	Path      string
	LocalPath string
	Commit    string

	ProjectFS     fs.FS
	ProjectPath   string
	ProjectSubdir string
	PackageSubdir string

	ModuleRootPath string
	ModulePath     string
	GoImportPath   string
}

// Resolver turns an ImportRef into a Source. Implementations cover one
// kind of import each (local filesystem, remote git, etc.); callers
// dispatch by type-switching on the ref.
type Resolver interface {
	Resolve(ref ImportRef) (*Source, error)
}

// ContextResolver resolves an import from the package source that declared it.
type ContextResolver interface {
	ResolveFrom(ref ImportRef, parent *Source) (*Source, error)
}

// SourceKind classifies a resolved import source.
type SourceKind int

const (
	SourceInvalid SourceKind = iota
	SourceUBLibrary
	SourceGoLibrary
	SourceFactory
)

// SourceClassification is the import-source category and related facts.
type SourceClassification struct {
	Kind                SourceKind
	HasCompositeExports bool
}

type parsedSourceUBFile struct {
	name     string
	src      []byte
	readErr  error
	file     *syntax.File
	parseErr error
	lowerErr error
}

// ClassifySource classifies a resolved source for import walkers.
func ClassifySource(source *Source) SourceClassification {
	classification, _ := classifySourceWithFiles(source)
	return classification
}

func classifySourceWithFiles(source *Source) (SourceClassification, []parsedSourceUBFile) {
	if source == nil || source.FS == nil {
		return SourceClassification{Kind: SourceInvalid}, nil
	}
	matches, err := ListUBSourceFiles(source.FS)
	if err != nil {
		if IsGoLibrary(source) {
			return SourceClassification{Kind: SourceGoLibrary}, nil
		}
		return SourceClassification{Kind: SourceInvalid}, nil
	}
	parsed := make([]parsedSourceUBFile, 0, len(matches))
	hasFactory := false
	hasExports := false
	for _, name := range matches {
		b, readErr := fs.ReadFile(source.FS, name)
		entry := parsedSourceUBFile{name: name, src: b, readErr: readErr}
		if readErr != nil {
			hasExports = true
			parsed = append(parsed, entry)
			continue
		}
		raw, parseErr := lang.ParseSource(name, b)
		if parseErr != nil {
			entry.parseErr = parseErr
			if !isMetadataFileName(name) {
				hasExports = true
			}
			parsed = append(parsed, entry)
			continue
		}
		sf, serrs := syntax.LowerFile(raw)
		entry.file = sf
		if serrs.Len() > 0 {
			entry.lowerErr = serrs.Err()
			if !isMetadataFileName(name) {
				hasExports = true
			}
		} else if sf.Kind == syntax.FileLibrary {
			hasExports = true
		}
		if cleanSourceName(name) == "factory.ub" && sf != nil && sf.Kind == syntax.FileFactory {
			hasFactory = true
		}
		parsed = append(parsed, entry)
	}
	if hasFactory {
		return SourceClassification{Kind: SourceFactory, HasCompositeExports: hasExports}, parsed
	}
	if hasExports {
		return SourceClassification{Kind: SourceUBLibrary, HasCompositeExports: true}, parsed
	}
	if IsGoLibrary(source) {
		return SourceClassification{Kind: SourceGoLibrary}, nil
	}
	return SourceClassification{Kind: SourceInvalid}, nil
}

// IsUBLibrary reports whether s is a UB-implemented library: a directory
// with at least one source-declared composite export and no factory source.
// Project and project-lock files do not make a package importable by themselves.
// A malformed non-metadata `.ub` file is treated as a UB library candidate
// so the library parser can return the source diagnostic.
func IsUBLibrary(s *Source) bool {
	return !ContainsFactorySource(s) && HasCompositeExports(s)
}

// IsGoLibrary reports whether s looks like a Go library package or module.
func IsGoLibrary(s *Source) bool {
	if s == nil || s.FS == nil {
		return false
	}
	if info, err := fs.Stat(s.FS, "go.mod"); err == nil && !info.IsDir() {
		return true
	}
	matches, err := fs.Glob(s.FS, "*.go")
	return err == nil && len(matches) > 0
}

// HasCompositeExports reports whether s has source-declared composite exports.
func HasCompositeExports(s *Source) bool {
	if s == nil || s.FS == nil {
		return false
	}
	matches, err := ListUBSourceFiles(s.FS)
	if err != nil {
		return false
	}
	for _, name := range matches {
		if sourceFileMayBeLibrary(s.FS, name) {
			return true
		}
	}
	return false
}

func sourceFileMayBeLibrary(fsys fs.FS, name string) bool {
	b, err := fs.ReadFile(fsys, name)
	if err != nil {
		return true
	}
	f, err := syntax.ParseSource(name, b)
	if err != nil {
		return !isMetadataFileName(name)
	}
	return f.Kind == syntax.FileLibrary
}

func isMetadataFileName(name string) bool {
	switch cleanSourceName(name) {
	case "project.ub", "project-lock.ub":
		return true
	default:
		return false
	}
}

func isReservedSourceFileName(name string) bool {
	switch cleanSourceName(name) {
	case "factory.ub", "project.ub", "project-lock.ub":
		return true
	default:
		return false
	}
}

func cleanSourceName(name string) string {
	return strings.TrimPrefix(name, "./")
}

// ContainsFactorySource reports whether s has a root file that declares a
// runnable factory instead of an importable library.
func ContainsFactorySource(s *Source) bool {
	if s == nil || s.FS == nil {
		return false
	}
	b, err := fs.ReadFile(s.FS, "factory.ub")
	if err != nil {
		return false
	}
	f, err := syntax.ParseSource("factory.ub", b)
	if err != nil {
		return false
	}
	return f.Kind == syntax.FileFactory && f.Factory != nil
}
