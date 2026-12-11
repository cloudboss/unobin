package resolve

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	pathpkg "path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/semver"

	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/lang/parse"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
	"github.com/cloudboss/unobin/pkg/projectmarker"
)

// UBKey is the dedup key for a UB-library import. Remote imports key on
// URL, subdir, and version; the `//<subdir>` segment is included only
// when the import names a subdirectory, so root-of-repo refs read
// cleanly in cycle errors and other diagnostics. Local imports key on
// path.
func UBKey(ref ImportRef) string {
	switch r := ref.(type) {
	case *RemoteImport:
		path := r.URL
		if r.Subdir != "" {
			path += "//" + r.Subdir
		}
		return "remote:" + path + "@" + r.Version
	case *LocalImport:
		return "local:" + r.Path
	}
	return ""
}

// ResolutionKind tags how an import was resolved.
type ResolutionKind int

const (
	// ResolutionGo names a Go-library import: a remote ref whose resolved
	// source is not a UB library.
	ResolutionGo ResolutionKind = iota + 1
	// ResolutionUB names a UB-library import: a ref whose resolved source
	// has importable UB files at its root.
	ResolutionUB
)

// Resolution describes one import after the walker reaches it. For Go
// imports, Path is the canonical Go-import path (URL plus subdir when
// present) and Version is the pinned version. For UB imports,
// CanonicalKey is the dedup key (see UBKey) and visitors look up their
// per-library state by that key. SourcePath is the resolved import's
// on-disk directory for source inspection.
type Resolution struct {
	Kind         ResolutionKind
	LocalAlias   string
	Ref          ImportRef
	Path         string
	Version      string
	CanonicalKey string
	SourcePath   string

	ModulePath     string
	ModuleRootPath string
	GoImportPath   string
}

// UBLibrary has everything the visitor needs about a UB library the
// first time the walker reaches it. SyntaxBodies maps node kind and
// composite name to typed source declarations. SourceFiles maps parser
// filenames to source metadata for syntax-body spans. BodyImports maps
// the same kind and name to the resolved imports declared by that body,
// in alias-sorted order so callers see a stable view across runs.
type UBLibrary struct {
	SyntaxBodies map[string]map[string]syntax.FactoryBody
	SourceFiles  map[string]syntax.SourceFileSpec
	BodyImports  map[string]map[string][]Resolution
	Entries      []CompositeEntry
	Source       *Source
}

type CompositeEntry struct {
	Kind       string
	Name       string
	SyntaxBody syntax.FactoryBody
	SourceFile syntax.SourceFileSpec
}

func (l *UBLibrary) CompositeEntries() []CompositeEntry {
	if l == nil {
		return nil
	}
	entries := slices.Clone(l.Entries)
	slices.SortFunc(entries, func(a, b CompositeEntry) int {
		if a.Name != b.Name {
			return strings.Compare(a.Name, b.Name)
		}
		return strings.Compare(a.Kind, b.Kind)
	})
	return entries
}

// UBVisitor is implemented by callers that want to consume the walked
// import graph. The walker invokes its methods as it descends.
type UBVisitor interface {
	// OnGoImport is called for every site whose import resolves to a
	// Go library. May fire multiple times with the same path when the
	// same library is imported from several sites; visitors that need
	// uniqueness dedup themselves.
	OnGoImport(alias, path, modulePath, version string) error
	// OnUBLibrary is called once per canonical key. alias is the local
	// alias of whichever site first reached the library (which matters
	// when the visitor names a directory or package after it).
	OnUBLibrary(alias, canonicalKey string, ref ImportRef, lib *UBLibrary) error
}

// WalkUB walks refs and every UB library they transitively reach,
// invoking the visitor for each import. The returned slice mirrors
// refs in resolved form, alias-sorted, so callers can build their own
// alias-to-resolution map without per-site visitor callbacks. Cycles
// through UB libraries are reported as errors.
//
// versions maps a repository URL to the version selected for it in
// project-lock; every remote import is walked at its repository's selected
// version. A remote import whose repository is not in the map has no
// version and is an error: project-lock must supply it.
func WalkUB(
	refs map[string]ImportRef, resolver Resolver, v UBVisitor, versions map[string]string,
) ([]Resolution, error) {
	return WalkUBFrom(refs, resolver, v, versions, nil)
}

// WalkUBFrom is WalkUB with the package source that declared refs.
func WalkUBFrom(
	refs map[string]ImportRef,
	resolver Resolver,
	v UBVisitor,
	versions map[string]string,
	source *Source,
) ([]Resolution, error) {
	w := &ubWalker{
		resolver:         resolver,
		visitor:          v,
		versions:         versions,
		factoryRoot:      factoryRootSource(source),
		parsed:           map[string]*UBLibrary{},
		inProgress:       map[string]bool{},
		goModuleProjects: map[string]string{},
		goPackageModules: map[string]string{},
	}
	return w.walkRefs(refs, "", source, sourceKey(source, ""))
}

type ubWalker struct {
	resolver         Resolver
	visitor          UBVisitor
	versions         map[string]string
	factoryRoot      *Source
	parsed           map[string]*UBLibrary
	inProgress       map[string]bool
	goModuleProjects map[string]string
	goPackageModules map[string]string
	sourceRevisions  map[*Source][32]byte
}

// ProjectLockVersion returns ref with a selected project-lock version when
// versions contains an owner for its remote project. Local imports and
// dependencies absent from the map are returned unchanged.
func ProjectLockVersion(ref ImportRef, versions map[string]string) ImportRef {
	return (&ubWalker{versions: versions}).projectLockVersion(ref)
}

func (w *ubWalker) projectLockVersion(ref ImportRef) ImportRef {
	r, ok := ref.(*RemoteImport)
	if !ok {
		return ref
	}
	owner, found := w.ownerFor(r)
	if !found {
		return ref
	}
	clone := *r
	clone.ProjectSubdir = owner.projectSubdir
	clone.PackageSubdir = r.Subdir
	clone.Version = owner.version
	return &clone
}

type remoteOwner struct {
	projectSubdir string
	version       string
}

func factoryRootSource(source *Source) *Source {
	if ContainsFactorySource(source) {
		return source
	}
	return nil
}

func (w *ubWalker) ownerFor(r *RemoteImport) (remoteOwner, bool) {
	var best remoteOwner
	bestLen := -1
	for id, version := range w.versions {
		url, subdir, err := SplitRepoSubdir(id)
		if err != nil || url != r.URL {
			continue
		}
		if !remoteProjectContains(subdir, r.Subdir) {
			continue
		}
		if n := len(subdir); n > bestLen {
			best = remoteOwner{projectSubdir: subdir, version: version}
			bestLen = n
		}
	}
	return best, bestLen >= 0
}

func remoteProjectContains(projectSubdir, packageSubdir string) bool {
	if projectSubdir == "" {
		return true
	}
	if packageSubdir == projectSubdir {
		return true
	}
	return strings.HasPrefix(packageSubdir, projectSubdir+"/")
}

// CheckRemotePackageBoundary reports when a remote package is inside a nested
// project outside its selected owner.
func CheckRemotePackageBoundary(r *RemoteImport, source *Source) error {
	return checkRemotePackageBoundary(r, source)
}

func checkRemotePackageBoundary(r *RemoteImport, source *Source) error {
	if source == nil || source.ProjectFS == nil {
		return nil
	}
	projectSubdir := remoteProjectSubdir(r)
	packageSubdir := remotePackageSubdir(r)
	packageRel, err := packageSubdirInProject(projectSubdir, packageSubdir)
	if err != nil {
		return err
	}
	if packageRel == "" || packageRel == "." {
		return nil
	}
	current := "."
	for part := range strings.SplitSeq(packageRel, "/") {
		if part == "" || part == "." {
			continue
		}
		current = pathpkg.Join(current, part)
		marker, err := projectmarker.Classify(source.ProjectFS, current)
		if err != nil {
			return err
		}
		if marker.Kind != projectmarker.None {
			return remoteNestedProjectError(r, projectSubdir, packageSubdir, current)
		}
	}
	return nil
}

func remoteNestedProjectError(
	r *RemoteImport, projectSubdir, packageSubdir, nestedRel string,
) error {
	project := remoteProjectID(r.URL, projectSubdir)
	pkg := remoteProjectID(r.URL, packageSubdir)
	nestedSubdir := nestedRel
	if projectSubdir != "" {
		nestedSubdir = pathpkg.Join(projectSubdir, nestedRel)
	}
	nested := remoteProjectID(r.URL, nestedSubdir)
	return fmt.Errorf(
		"selected project %s does not own package %s; "+
			"the package is inside nested project %s; "+
			"add that project to project.requires or replace it directly",
		project, pkg, nested)
}

func remoteProjectID(url, subdir string) string {
	if subdir == "" || subdir == "." {
		return url
	}
	return url + "//" + subdir
}

// walkRefs walks each ref in alias order. repo is the repository the
// declaring body lives in (empty at the factory root); it scopes the
// internal-visibility check.
func (w *ubWalker) walkRefs(
	refs map[string]ImportRef,
	repo string,
	source *Source,
	fromKey string,
) ([]Resolution, error) {
	aliases := sortedAliases(refs)
	out := make([]Resolution, 0, len(aliases))
	for _, alias := range aliases {
		res, err := w.walkOne(alias, refs[alias], repo, source, fromKey)
		if err != nil {
			return nil, err
		}
		out = append(out, res)
	}
	return out, nil
}

func (w *ubWalker) walkOne(
	alias string,
	ref ImportRef,
	repo string,
	parent *Source,
	fromKey string,
) (Resolution, error) {
	ref = w.projectLockVersion(ref)
	if r, ok := ref.(*RemoteImport); ok && r.Version == "" {
		return Resolution{}, fmt.Errorf(
			"import %q: no version for %s in project-lock.ub; run `unobin deps sync`",
			alias, remoteImportID(r))
	}
	if r, ok := crossRepoInternal(repo, ref); ok {
		return Resolution{}, internalImportError(alias, r)
	}
	source, err := w.resolveImport(ref, parent)
	if err != nil {
		return Resolution{}, fmt.Errorf("import %q: %w", alias, err)
	}
	if r, ok := ref.(*RemoteImport); ok {
		if err := checkRemotePackageBoundary(r, source); err != nil {
			return Resolution{}, fmt.Errorf("import %q: %w", alias, err)
		}
	}
	_, local := ref.(*LocalImport)
	classification, preParsed := classifySourceWithFiles(source)
	switch classification.Kind {
	case SourceFactory:
		if !local || !w.isSelfFactoryImport(ref, parent, source) {
			return Resolution{}, fmt.Errorf("import %q: a factory cannot be imported", alias)
		}
		if !classification.HasCompositeExports {
			return Resolution{}, fmt.Errorf("import %q: %s is not a UB library", alias, localPath(ref))
		}
		return w.handleUBImport(alias, ref, source, repo, fromKey, preParsed)
	case SourceUBLibrary:
		return w.handleUBImport(alias, ref, source, repo, fromKey, preParsed)
	case SourceGoLibrary:
		return w.handleGoImport(alias, ref, source)
	default:
		return Resolution{}, fmt.Errorf(
			"import %q: %s is not a UB library or Go library", alias, importPath(ref))
	}
}

func (w *ubWalker) resolveImport(ref ImportRef, parent *Source) (*Source, error) {
	return ResolveImportFrom(w.resolver, ref, parent)
}

func (w *ubWalker) isSelfFactoryImport(ref ImportRef, parent, target *Source) bool {
	if !sameSource(parent, w.factoryRoot) {
		return false
	}
	if sameSource(target, w.factoryRoot) {
		return true
	}
	li, ok := ref.(*LocalImport)
	return ok && filepath.Clean(li.Path) == "."
}

func sameSource(a, b *Source) bool {
	if a == nil || b == nil {
		return false
	}
	if a.Path != "" && b.Path != "" {
		return sameDir(a.Path, b.Path)
	}
	return a == b
}

// ResolveImportFrom resolves ref using parent source context when available.
func ResolveImportFrom(resolver Resolver, ref ImportRef, parent *Source) (*Source, error) {
	if li, ok := ref.(*LocalImport); ok && parent != nil {
		return ResolveLocalSource(li, parent)
	}
	if resolver, ok := resolver.(ContextResolver); ok && parent != nil {
		return resolver.ResolveFrom(ref, parent)
	}
	return resolver.Resolve(ref)
}

func (w *ubWalker) handleGoImport(
	alias string, ref ImportRef, source *Source,
) (Resolution, error) {
	r, ok := ref.(*RemoteImport)
	if !ok {
		return Resolution{}, LocalGoImportError(alias, ref.(*LocalImport).Path, source)
	}
	path := remoteGoImportPath(r)
	if source.GoImportPath != "" {
		path = source.GoImportPath
	}
	modulePath := path
	if source.ModulePath != "" {
		modulePath = source.ModulePath
		if err := validateGoModulePath(r, modulePath); err != nil {
			return Resolution{}, err
		}
	}
	if err := w.checkGoImportConflict(r, path, modulePath); err != nil {
		return Resolution{}, err
	}
	if w.visitor != nil {
		if err := w.visitor.OnGoImport(alias, path, modulePath, r.Version); err != nil {
			return Resolution{}, fmt.Errorf("import %q: %w", alias, err)
		}
	}
	return Resolution{
		Kind:           ResolutionGo,
		LocalAlias:     alias,
		Ref:            ref,
		Path:           path,
		Version:        r.Version,
		SourcePath:     source.Path,
		ModulePath:     modulePath,
		ModuleRootPath: source.ModuleRootPath,
		GoImportPath:   path,
	}, nil
}

func remoteGoImportPath(r *RemoteImport) string {
	path := r.URL
	if r.Subdir != "" {
		path += "/" + r.Subdir
	}
	return path
}

func (w *ubWalker) checkGoImportConflict(
	r *RemoteImport, path, modulePath string,
) error {
	projectID := remoteProjectID(r.URL, remoteProjectSubdir(r))
	if previous, ok := w.goModuleProjects[modulePath]; ok && previous != projectID {
		return fmt.Errorf("go module %s is resolved by both %s and %s",
			modulePath, previous, projectID)
	}
	w.goModuleProjects[modulePath] = projectID

	if previous, ok := w.goPackageModules[path]; ok && previous != modulePath {
		return fmt.Errorf("go package %s is resolved by both modules %s and %s",
			path, previous, modulePath)
	}
	w.goPackageModules[path] = modulePath
	return nil
}

// ValidateGoModulePath checks a discovered Go module path against a remote import version.
func ValidateGoModulePath(r *RemoteImport, modulePath string) error {
	return validateGoModulePath(r, modulePath)
}

func validateGoModulePath(r *RemoteImport, modulePath string) error {
	version := r.Version
	if version == "v0.0.0-unobin-replaced" {
		return nil
	}
	if unprefixed, ok := unprefixedVersion(remoteProjectSubdir(r), version); ok {
		version = unprefixed
	}
	major, ok := realVersionMajor(version)
	if !ok || modulePath == "" {
		return nil
	}
	moduleMajor, hasModuleMajor, err := moduleMajorSuffix(modulePath)
	if err != nil {
		return err
	}
	failure := func(message string) error {
		dependency := r.URL
		if subdir := remoteProjectSubdir(r); subdir != "" {
			dependency += "//" + subdir
		}
		return &ModulePathError{
			Dependency: dependency, ModulePath: modulePath, Version: version, Message: message,
		}
	}
	if major < 2 && hasModuleMajor && moduleMajor >= 2 {
		return failure(fmt.Sprintf("module %s cannot use version %s; module path requires v%d",
			modulePath, version, moduleMajor))
	}
	expectedBase := remoteProjectBase(r)
	if !moduleBaseMatches(modulePath, expectedBase, major) {
		return failure(fmt.Sprintf("module %s cannot serve %s; module path must be %s",
			modulePath, expectedBase, expectedBase))
	}
	if major >= 2 {
		if !hasModuleMajor || moduleMajor != major {
			return failure(fmt.Sprintf("module %s cannot use version %s; module path must end in /v%d",
				modulePath, version, major))
		}
		return nil
	}
	return nil
}

func realVersionMajor(version string) (int, bool) {
	if version == "" || !semver.IsValid(version) {
		return 0, false
	}
	major, err := strconv.Atoi(strings.TrimPrefix(semver.Major(version), "v"))
	if err != nil {
		return 0, false
	}
	return major, true
}

func remoteProjectBase(r *RemoteImport) string {
	base := r.URL
	projectSubdir := remoteProjectSubdir(r)
	if projectSubdir != "" {
		base += "/" + projectSubdir
	}
	return base
}

func moduleBaseMatches(modulePath, expectedBase string, selectedMajor int) bool {
	if modulePath == expectedBase {
		return true
	}
	return selectedMajor >= 2 && modulePath == fmt.Sprintf("%s/v%d", expectedBase, selectedMajor)
}

func moduleMajorSuffix(modulePath string) (int, bool, error) {
	last := modulePath
	if i := strings.LastIndex(modulePath, "/"); i >= 0 {
		last = modulePath[i+1:]
	}
	if len(last) < 2 || last[0] != 'v' {
		return 0, false, nil
	}
	for _, r := range last[1:] {
		if r < '0' || r > '9' {
			return 0, false, nil
		}
	}
	major, err := strconv.Atoi(last[1:])
	if err != nil {
		return 0, false, fmt.Errorf("module path %q: invalid major suffix %q", modulePath, last)
	}
	return major, true, nil
}

// LocalGoImportError explains why a local import did not resolve to a UB
// library. When the local source is a Go module (it has a go.mod), a path
// import cannot work -- a Go library becomes a go.mod require, which needs
// a module path -- so the error shows how to import it by module path and
// replace it with the local path, naming the file each entry belongs in.
func LocalGoImportError(alias, path string, source *Source) error {
	module := localModulePath(source)
	if module == "" {
		return fmt.Errorf("import %q: %s is not a UB library", alias, path)
	}
	return fmt.Errorf("import %q: %s is a Go library (module %s), which cannot be "+
		"imported by path. Import it by its module path and replace it locally:\n"+
		"  in the .ub file: imports: { %s: '%s' }\n"+
		"  in project.ub:  project: { replace: { '%s': '%s' } }",
		alias, path, module, alias, module, module, path)
}

// localModulePath returns the module path declared in the source's go.mod,
// or an empty string when there is none.
func localModulePath(source *Source) string {
	b, err := fs.ReadFile(source.FS, "go.mod")
	if err != nil {
		return ""
	}
	return modfile.ModulePath(b)
}

func remoteImportID(r *RemoteImport) string {
	if r.Subdir == "" {
		return r.URL
	}
	return r.URL + "//" + r.Subdir
}

func importPath(ref ImportRef) string {
	switch r := ref.(type) {
	case *LocalImport:
		return r.Path
	case *RemoteImport:
		return remoteImportID(r)
	default:
		return ""
	}
}

func localPath(ref ImportRef) string {
	if li, ok := ref.(*LocalImport); ok {
		return li.Path
	}
	return ""
}

func sourceKey(source *Source, fallback string) string {
	if path := sourceLocalPath(source); path != "" {
		return "source:" + filepath.Clean(path)
	}
	return fallback
}

func resolvedUBKey(ref ImportRef, source *Source, fromKey string) string {
	if _, ok := ref.(*LocalImport); ok {
		if path := sourceLocalPath(source); path != "" {
			return "local:" + filepath.Clean(path)
		}
		if fromKey != "" {
			return "local:" + fromKey + ":" + localPath(ref)
		}
	}
	return UBKey(ref)
}

func (w *ubWalker) handleUBImport(
	alias string,
	ref ImportRef,
	source *Source,
	repo string,
	fromKey string,
	preParsed []parsedSourceUBFile,
) (Resolution, error) {
	key := resolvedUBKey(ref, source, fromKey)
	if _, alreadyParsed := w.parsed[key]; alreadyParsed {
		return Resolution{
			Kind:         ResolutionUB,
			LocalAlias:   alias,
			Ref:          ref,
			CanonicalKey: key,
			SourcePath:   source.Path,
		}, nil
	}
	if w.inProgress[key] {
		return Resolution{}, fmt.Errorf("import cycle through %s", key)
	}
	w.inProgress[key] = true
	defer delete(w.inProgress, key)

	lib, err := w.parseLibrary(source, preParsed)
	if err != nil {
		return Resolution{}, fmt.Errorf("import %q: %w", alias, err)
	}
	applyUBLibrarySourceDisplayPaths(lib, ref, resolvedUBLibraryPath(ref, source))
	lib.BodyImports = map[string]map[string][]Resolution{}
	for _, entry := range lib.CompositeEntries() {
		bodyRefs, errs := libraryBodyImports(entry)
		if len(errs) > 0 {
			return Resolution{}, errors.Join(errs...)
		}
		resols, err := w.walkRefs(bodyRefs, repoOf(repo, ref), source, key)
		if err != nil {
			return Resolution{}, fmt.Errorf(
				"import %q: composite %q: %w", alias, entry.Name, err)
		}
		if lib.BodyImports[entry.Kind] == nil {
			lib.BodyImports[entry.Kind] = map[string][]Resolution{}
		}
		lib.BodyImports[entry.Kind][entry.Name] = resols
	}
	w.parsed[key] = lib
	if w.visitor != nil {
		if err := w.visitor.OnUBLibrary(alias, key, ref, lib); err != nil {
			return Resolution{}, fmt.Errorf("import %q: %w", alias, err)
		}
	}
	return Resolution{
		Kind:         ResolutionUB,
		LocalAlias:   alias,
		Ref:          ref,
		CanonicalKey: key,
		SourcePath:   source.Path,
	}, nil
}

// ParseUBLibrarySource reads a UB library's composite bodies from
// source-declared composite export files.
func ParseUBLibrarySource(source *Source) (*UBLibrary, error) {
	return (&ubWalker{}).parseLibrary(source, nil)
}

// parseLibrary reads a UB library's composite bodies from source-declared
// composite export files.
func libraryBodyImports(entry CompositeEntry) (map[string]ImportRef, []error) {
	return ExtractSyntaxBodyImports(entry.SyntaxBody)
}

func (w *ubWalker) parseLibrary(
	source *Source,
	preParsed []parsedSourceUBFile,
) (*UBLibrary, error) {
	if preParsed != nil {
		return w.buildLibraryFromParsed(source, preParsed)
	}
	matches, err := fs.Glob(source.FS, "*.ub")
	if err != nil {
		return nil, err
	}
	slices.Sort(matches)
	var files map[string][]byte
	if w.sourceRevisions != nil {
		files = make(map[string][]byte, len(matches))
	}
	syntaxBodies := make(map[string]map[string]syntax.FactoryBody, len(matches))
	sourceFiles := make(map[string]syntax.SourceFileSpec, len(matches))
	var entries []CompositeEntry
	for _, filename := range matches {
		b, err := readSourceFile(source, filename)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", filename, err)
		}
		if files != nil {
			files[filename] = b
		}
		sourceFile := librarySourceFileSpec(source, filename, b)
		added, err := addSourceDeclaredLibraryFile(
			filename,
			b,
			sourceFile,
			syntaxBodies,
			&entries,
		)
		if err != nil {
			return nil, err
		}
		if added {
			sourceFiles[filename] = sourceFile
		}
	}
	if w.sourceRevisions != nil {
		digest := sourceDigest(files)
		if previous, found := w.sourceRevisions[source]; found && previous != digest {
			return nil, fmt.Errorf("UB source changed while resolving imports: %s", source.Path)
		}
		w.sourceRevisions[source] = digest
	}
	return &UBLibrary{
		SyntaxBodies: syntaxBodies,
		SourceFiles:  sourceFiles,
		Entries:      entries,
		Source:       source,
	}, nil
}

func (w *ubWalker) buildLibraryFromParsed(
	source *Source,
	preParsed []parsedSourceUBFile,
) (*UBLibrary, error) {
	var files map[string][]byte
	if w.sourceRevisions != nil {
		files = make(map[string][]byte, len(preParsed))
	}
	syntaxBodies := make(map[string]map[string]syntax.FactoryBody, len(preParsed))
	sourceFiles := make(map[string]syntax.SourceFileSpec, len(preParsed))
	var entries []CompositeEntry
	for _, item := range preParsed {
		if item.readErr != nil {
			return nil, fmt.Errorf("read %s: %w", item.name, item.readErr)
		}
		if files != nil {
			files[item.name] = item.src
		}
		sourceFile := librarySourceFileSpec(source, item.name, item.src)
		added, err := addParsedLibraryFile(
			item.name,
			item.file,
			item.parseErr,
			item.lowerErr,
			sourceFile,
			syntaxBodies,
			&entries,
		)
		if err != nil {
			return nil, err
		}
		if added {
			sourceFiles[item.name] = sourceFile
		}
	}
	if w.sourceRevisions != nil {
		digest := sourceDigest(files)
		if previous, found := w.sourceRevisions[source]; found && previous != digest {
			return nil, fmt.Errorf("UB source changed while resolving imports: %s", source.Path)
		}
		w.sourceRevisions[source] = digest
	}
	return &UBLibrary{
		SyntaxBodies: syntaxBodies,
		SourceFiles:  sourceFiles,
		Entries:      entries,
		Source:       source,
	}, nil
}

func librarySourceFileSpec(source *Source, filename string, src []byte) syntax.SourceFileSpec {
	packageRelPath := filepath.ToSlash(filename)
	return syntax.SourceFileSpec{
		ProjectRelPath: libraryProjectRelPath(source, filename),
		PackageRelPath: packageRelPath,
		LineStarts:     parse.LineStarts(src),
	}
}

func libraryProjectRelPath(source *Source, filename string) string {
	filename = filepath.ToSlash(filename)
	if source == nil {
		return filename
	}
	if source.ProjectPath != "" && source.Path != "" {
		fullPath := filepath.Join(source.Path, filepath.FromSlash(filename))
		if rel, err := filepath.Rel(source.ProjectPath, fullPath); err == nil {
			return filepath.ToSlash(rel)
		}
	}
	if source.Path != "" {
		if projectDir, ok, err := nearestProjectDir(source.Path); err == nil && ok {
			fullPath := filepath.Join(source.Path, filepath.FromSlash(filename))
			if rel, err := filepath.Rel(projectDir, fullPath); err == nil {
				return filepath.ToSlash(rel)
			}
		}
	}
	if source.PackageSubdir != "" {
		return pathpkg.Join(source.PackageSubdir, filename)
	}
	return filename
}

func applyUBLibrarySourceDisplayPaths(lib *UBLibrary, ref ImportRef, libraryPath string) {
	if lib == nil || len(lib.SourceFiles) == 0 {
		return
	}
	for file, spec := range lib.SourceFiles {
		spec = ubLibrarySourceDisplaySpec(spec, ref, libraryPath, lib.Source)
		lib.SourceFiles[file] = spec
	}
	for i := range lib.Entries {
		lib.Entries[i].SourceFile = ubLibrarySourceDisplaySpec(
			lib.Entries[i].SourceFile,
			ref,
			libraryPath,
			lib.Source,
		)
	}
}

func ubLibrarySourceDisplaySpec(
	spec syntax.SourceFileSpec,
	ref ImportRef,
	libraryPath string,
	source *Source,
) syntax.SourceFileSpec {
	if spec.ProjectRelPath == spec.PackageRelPath {
		spec.ProjectRelPath = libraryProjectRelPathFromRef(ref, spec.PackageRelPath)
	}
	spec.LibraryPath = libraryPath
	displaySpec := spec
	if _, local := ref.(*LocalImport); local {
		localPath := sourceLocalPath(source)
		switch {
		case localPath != "" && !filepath.IsAbs(localPath):
			displaySpec.ProjectRelPath = filepath.ToSlash(
				filepath.Join(localPath, filepath.FromSlash(spec.PackageRelPath)),
			)
		default:
			displaySpec.ProjectRelPath = libraryProjectRelPathFromRef(
				ref,
				spec.PackageRelPath,
			)
		}
	}
	spec.DisplayPath = librarySourceDisplayPath(displaySpec)
	return spec
}

func libraryProjectRelPathFromRef(ref ImportRef, packageRelPath string) string {
	switch r := ref.(type) {
	case *LocalImport:
		if r.Path == "" || filepath.IsAbs(r.Path) {
			return packageRelPath
		}
		clean := filepath.ToSlash(filepath.Clean(r.Path))
		if clean == "." {
			return packageRelPath
		}
		return pathpkg.Join(clean, packageRelPath)
	case *RemoteImport:
		packageSubdir := remotePackageSubdir(r)
		if packageSubdir == "" {
			return packageRelPath
		}
		return pathpkg.Join(packageSubdir, packageRelPath)
	default:
		return packageRelPath
	}
}

func librarySourceDisplayPath(spec syntax.SourceFileSpec) string {
	rel := spec.ProjectRelPath
	if rel == "" {
		rel = spec.PackageRelPath
	}
	if spec.LibraryPath == "" {
		return filepath.ToSlash(rel)
	}
	if rel == "" {
		return spec.LibraryPath
	}
	return spec.LibraryPath + " (" + filepath.ToSlash(rel) + ")"
}

func resolvedUBLibraryPath(ref ImportRef, source *Source) string {
	switch r := ref.(type) {
	case *RemoteImport:
		packagePath := r.URL
		packageSubdir := remotePackageSubdir(r)
		if packageSubdir == "" && source != nil {
			packageSubdir = source.PackageSubdir
		}
		if packageSubdir != "" {
			packagePath += "//" + packageSubdir
		}
		return packagePath
	case *LocalImport:
		if path := sourceLocalPath(source); path != "" {
			return "local:" + filepath.Clean(path)
		}
		if r.Path != "" {
			return "local:" + filepath.Clean(r.Path)
		}
	}
	if source != nil && source.Path != "" {
		return "local:" + filepath.Clean(source.Path)
	}
	return ""
}

func sourceLocalPath(source *Source) string {
	if source == nil {
		return ""
	}
	if source.LocalPath != "" {
		return source.LocalPath
	}
	return source.Path
}

func addSourceDeclaredLibraryFile(
	filename string,
	src []byte,
	sourceFile syntax.SourceFileSpec,
	syntaxBodies map[string]map[string]syntax.FactoryBody,
	entries *[]CompositeEntry,
) (bool, error) {
	f, err := lang.ParseSource(filename, src)
	if err != nil {
		return false, err
	}
	sf, serrs := syntax.LowerFile(f)
	var lowerErr error
	if serrs.Len() > 0 {
		lowerErr = serrs.Err()
	}
	return addParsedLibraryFile(filename, sf, nil, lowerErr, sourceFile, syntaxBodies, entries)
}

func addParsedLibraryFile(
	filename string,
	sf *syntax.File,
	parseErr error,
	lowerErr error,
	sourceFile syntax.SourceFileSpec,
	syntaxBodies map[string]map[string]syntax.FactoryBody,
	entries *[]CompositeEntry,
) (bool, error) {
	if parseErr != nil {
		return false, parseErr
	}
	if lowerErr != nil {
		if sf != nil && sf.Kind == syntax.FileUnknown && !isReservedSourceFileName(filename) {
			return false, fmt.Errorf("library file %q must contain composite declarations", filename)
		}
		return false, lowerErr
	}
	if sf == nil || sf.Kind != syntax.FileLibrary || sf.Library == nil {
		if sf != nil && skippableLibraryPackageFile(sf.Kind) {
			return false, nil
		}
		return false, fmt.Errorf("library file %q must contain composite declarations", filename)
	}
	if verrs := syntax.ValidateFile(sf); verrs.Len() > 0 {
		return false, verrs.Err()
	}
	for _, export := range sf.Library.Exports {
		kind := string(export.Kind)
		if err := addSyntaxLibraryBody(export.Name.Name, kind, export.Body, syntaxBodies); err != nil {
			return false, err
		}
		*entries = append(*entries, CompositeEntry{
			Kind:       kind,
			Name:       export.Name.Name,
			SyntaxBody: export.Body,
			SourceFile: sourceFile,
		})
	}
	return len(sf.Library.Exports) > 0, nil
}

func skippableLibraryPackageFile(kind syntax.FileKind) bool {
	switch kind {
	case syntax.FileFactory, syntax.FileProject, syntax.FileProjectLock, syntax.FileStack:
		return true
	default:
		return false
	}
}

func addSyntaxLibraryBody(
	name string,
	kind string,
	body syntax.FactoryBody,
	bodies map[string]map[string]syntax.FactoryBody,
) error {
	if bodies[kind] == nil {
		bodies[kind] = map[string]syntax.FactoryBody{}
	}
	if _, dup := bodies[kind][name]; dup {
		return fmt.Errorf("%s composite %q is declared by more than one file", kind, name)
	}
	bodies[kind][name] = body
	return nil
}

func readSourceFile(s *Source, name string) ([]byte, error) {
	f, err := s.FS.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(f)
}

func sortedAliases(refs map[string]ImportRef) []string {
	out := make([]string, 0, len(refs))
	for a := range refs {
		out = append(out, a)
	}
	slices.Sort(out)
	return out
}
