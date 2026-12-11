package project

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"

	"github.com/cloudboss/unobin/pkg/deps"
	"github.com/cloudboss/unobin/pkg/diagnostic"
	"github.com/cloudboss/unobin/pkg/golibrary"
	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/lang/parse"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
	"github.com/cloudboss/unobin/pkg/projectmarker"
	"github.com/cloudboss/unobin/pkg/resolve"
	"github.com/cloudboss/unobin/pkg/toolchain"
)

// ParseFactorySyntaxSource parses source and returns typed source plus source metadata.
func ParseFactorySyntaxSource(
	path string,
	src []byte,
) (*syntax.File, syntax.SourceFileSpec, error) {
	raw, err := lang.ParseSource(path, src)
	if err != nil {
		return nil, syntax.SourceFileSpec{}, err
	}
	sf, err := syntax.LowerParsedSource(path, src, raw)
	if err != nil {
		return nil, syntax.SourceFileSpec{}, err
	}
	if sf.Kind != syntax.FileFactory || sf.Factory == nil {
		return nil, syntax.SourceFileSpec{}, fmt.Errorf("%s: expected factory declaration", path)
	}
	if verrs := syntax.ValidateFile(sf); verrs.Len() > 0 {
		return nil, syntax.SourceFileSpec{}, verrs.Err()
	}
	return sf, syntax.SourceFileSpec{
		DisplayPath:    path,
		ProjectRelPath: path,
		LineStarts:     parse.LineStarts(src),
	}, nil
}

// FactorySourcePath returns the factory source file named by path.
func FactorySourcePath(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return path, nil
	}
	candidate := filepath.Join(path, "factory.ub")
	info, err = os.Stat(candidate)
	if err == nil && !info.IsDir() {
		return candidate, nil
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	return "", fmt.Errorf("compile: %s has no factory.ub", path)
}

// DeriveStackName returns the stack name a source path implies: the
// lowercased basename of the file's directory.
func DeriveStackName(factoryPath string) string {
	abs, err := filepath.Abs(factoryPath)
	if err != nil {
		return "stack"
	}
	dir := filepath.Dir(abs)
	base := filepath.Base(dir)
	if base == "" || base == "." || base == string(filepath.Separator) {
		return "stack"
	}
	return strings.ToLower(base)
}

// GoMajorMinor returns the running Go toolchain's `<major>.<minor>` so
// generated go.mod directives match the current toolchain.
func GoMajorMinor() string {
	return goMajorMinorFromVersion(goruntime.Version())
}

func goMajorMinorFromVersion(version string) string {
	v := strings.TrimPrefix(version, "devel ")
	v = strings.TrimPrefix(v, "go")
	parts := strings.SplitN(v, ".", 3)
	if len(parts) >= 2 {
		major := leadingDigits(parts[0])
		minor := leadingDigits(parts[1])
		if major != "" && minor != "" {
			return major + "." + minor
		}
	}
	return v
}

func leadingDigits(s string) string {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	return s[:i]
}

// ProjectLockVersions reads dependency project-lock from dir and returns each
// repository's version, or nil when no project-lock is present.
func ProjectLockVersions(dir string) (map[string]string, error) {
	projectLock, err := readProjectLockOrNil(dir)
	if err != nil {
		return nil, err
	}
	if projectLock == nil {
		return nil, nil
	}
	return projectLock.RepoVersions()
}

// NewProjectResolver returns the default resolver for a project directory:
// a local resolver for relative paths and a remote resolver for everything else.
func NewProjectResolver(projectDir string) (resolve.Resolver, error) {
	remote, err := resolve.NewRemoteResolver()
	if err != nil {
		return nil, err
	}
	return &dispatchResolver{
		local:  resolve.NewLocalResolver(projectDir),
		remote: remote,
	}, nil
}

type dispatchResolver struct {
	local  *resolve.LocalResolver
	remote *resolve.RemoteResolver
}

func (r *dispatchResolver) Resolve(ref resolve.ImportRef) (*resolve.Source, error) {
	switch ref.(type) {
	case *resolve.LocalImport:
		return r.local.Resolve(ref)
	case *resolve.RemoteImport:
		return r.remote.Resolve(ref)
	}
	return nil, fmt.Errorf("unsupported import ref type %T", ref)
}

func (r *dispatchResolver) CachedSource(
	ref *resolve.RemoteImport, commit string,
) (*resolve.Source, bool, error) {
	return r.remote.CachedSource(ref, commit)
}

type cachedSourceResolver interface {
	CachedSource(*resolve.RemoteImport, string) (*resolve.Source, bool, error)
}

// WrapUnobinImportGuard wraps resolver to reject unreplaced imports from the
// unobin repository, which is toolchain-versioned.
func WrapUnobinImportGuard(resolver resolve.Resolver) resolve.Resolver {
	return &unobinImportGuard{wrapped: resolver}
}

type unobinImportGuard struct {
	wrapped resolve.Resolver
}

func (g *unobinImportGuard) Resolve(ref resolve.ImportRef) (*resolve.Source, error) {
	if ri, ok := ref.(*resolve.RemoteImport); ok && ri.URL == toolchain.UnobinModulePath {
		return nil, unobinImportGuardError()
	}
	return g.wrapped.Resolve(ref)
}

func (g *unobinImportGuard) CachedSource(
	ref *resolve.RemoteImport, commit string,
) (*resolve.Source, bool, error) {
	if ref != nil && ref.URL == toolchain.UnobinModulePath {
		return nil, false, unobinImportGuardError()
	}
	if cache, ok := g.wrapped.(cachedSourceResolver); ok {
		return cache.CachedSource(ref, commit)
	}
	return nil, false, nil
}

func unobinImportGuardError() error {
	return fmt.Errorf(
		"the unobin repository is toolchain-versioned and cannot be imported at a"+
			" dependency version; replace it locally for development:\n"+
			"  in project.ub: project: { replace: { '%s': '<path-to-unobin>' } }",
		toolchain.UnobinModulePath)
}

// WrapProjectLockSources reads remote Go and UB imports by commit and verifies UB hashes.
func WrapProjectLockSources(
	resolver resolve.Resolver,
	projectLock *deps.ProjectLock,
) resolve.Resolver {
	if projectLock == nil || len(projectLock.Deps) == 0 {
		return resolver
	}
	projects := make([]deps.ProjectID, 0, len(projectLock.Deps))
	entries := make(map[deps.Dependency]*deps.ProjectLockDep, len(projectLock.Deps))
	for id, entry := range projectLock.Deps {
		dep, err := deps.ParseDependency(id)
		if err != nil {
			continue
		}
		projects = append(projects, deps.ProjectIDFromDependency(dep))
		entries[dep] = entry
	}
	return &projectLockResolver{
		projectLock: projectLock,
		wrapped:     resolver,
		projects:    projects,
		entries:     entries,
		verifiedUB:  map[ubHashVerificationKey]error{},
	}
}

type ubHashVerificationKey struct {
	project deps.ProjectID
	commit  string
	hash    string
}

type projectLockResolver struct {
	projectLock *deps.ProjectLock
	wrapped     resolve.Resolver
	projects    []deps.ProjectID
	entries     map[deps.Dependency]*deps.ProjectLockDep
	mu          sync.Mutex
	verifiedUB  map[ubHashVerificationKey]error
}

func (r *projectLockResolver) Resolve(ref resolve.ImportRef) (*resolve.Source, error) {
	ri, ok := ref.(*resolve.RemoteImport)
	if !ok {
		return r.wrapped.Resolve(ref)
	}
	owner, entry, ok := r.ownerFor(ri)
	if !ok {
		return r.wrapped.Resolve(ref)
	}
	projectLockRef := *ri
	projectLockRef.ProjectSubdir = owner.Project.Subdir
	projectLockRef.PackageSubdir = ri.Subdir
	projectLockRef.Version = entry.Commit
	src, err := resolveLockedSource(r.wrapped, &projectLockRef)
	if err != nil {
		return nil, err
	}
	if entry.Kind == deps.ProjectLockKindUB {
		if err := r.verifyUBHash(owner.Project, entry); err != nil {
			return nil, err
		}
	}
	return src, nil
}

func (r *projectLockResolver) ownerFor(
	ri *resolve.RemoteImport,
) (deps.PackageOwner, *deps.ProjectLockDep, bool) {
	owner, ok := deps.MostSpecificProject(r.projects, deps.RemotePackage{
		URL:    ri.URL,
		Subdir: ri.Subdir,
	})
	if !ok {
		return deps.PackageOwner{}, nil, false
	}
	entry := r.entries[owner.Project.Dependency()]
	return owner, entry, entry != nil
}

func resolveLockedSource(
	resolver resolve.Resolver, ref *resolve.RemoteImport,
) (*resolve.Source, error) {
	if cache, ok := resolver.(cachedSourceResolver); ok {
		source, found, err := cache.CachedSource(ref, ref.Version)
		if found || err != nil {
			return source, err
		}
	}
	return resolver.Resolve(ref)
}

func (r *projectLockResolver) verifyUBHash(
	project deps.ProjectID,
	entry *deps.ProjectLockDep,
) error {
	key := ubHashVerificationKey{
		project: project,
		commit:  entry.Commit,
		hash:    entry.Hash,
	}
	r.mu.Lock()
	if err, verified := r.verifiedUB[key]; verified {
		r.mu.Unlock()
		return err
	}
	r.mu.Unlock()

	projectRef := &resolve.RemoteImport{
		URL:           project.URL,
		Subdir:        project.Subdir,
		ProjectSubdir: project.Subdir,
		PackageSubdir: project.Subdir,
		Version:       entry.Commit,
	}
	projectSrc, err := resolveLockedSource(r.wrapped, projectRef)
	if err != nil {
		return err
	}
	if err := requireUBProjectMarker(project, projectSrc.FS); err != nil {
		r.cacheUBHashResult(key, err)
		return err
	}
	hash, err := deps.HashUBProject(projectSrc.FS)
	if err != nil {
		return err
	}
	if hash != entry.Hash {
		err = fmt.Errorf(
			"%s: hash mismatch (selected %s, got %s)", project, entry.Hash, hash)
		r.cacheUBHashResult(key, err)
		return err
	}
	r.cacheUBHashResult(key, nil)
	return nil
}

func (r *projectLockResolver) cacheUBHashResult(key ubHashVerificationKey, err error) {
	r.mu.Lock()
	if r.verifiedUB == nil {
		r.verifiedUB = map[ubHashVerificationKey]error{}
	}
	r.verifiedUB[key] = err
	r.mu.Unlock()
}

func requireUBProjectMarker(project deps.ProjectID, fsys fs.FS) error {
	if fsys == nil {
		return fmt.Errorf("%s: expected UB project marker", project)
	}
	marker, err := projectmarker.ClassifyRoot(fsys)
	if err != nil {
		return err
	}
	if marker.Kind != projectmarker.UB {
		return fmt.Errorf("%s: expected UB project marker", project)
	}
	return nil
}

// WrapReplaces wraps resolver so that a replaced unobin and each
// project replace entry resolve to a local directory instead of
// fetching. Replace paths are taken relative to root.
func WrapReplaces(
	resolver resolve.Resolver, root, replaceUnobin string, replace map[deps.Dependency]string,
) (resolve.Resolver, error) {
	replacements := make([]localReplacement, 0, len(replace)+1)
	if len(replace) > 0 {
		for dep, path := range replace {
			if replaceUnobin != "" && dep == (deps.Dependency{URL: toolchain.UnobinModulePath}) {
				continue
			}
			abs, err := AbsReplacePath(root, path)
			if err != nil {
				return nil, err
			}
			if err := validateReplacementProject(dep, abs); err != nil {
				return nil, err
			}
			replacements = append(replacements, localReplacement{dep: dep, local: abs})
		}
	}
	if replaceUnobin != "" {
		abs, err := filepath.Abs(replaceUnobin)
		if err != nil {
			return nil, err
		}
		replacements = append(replacements, localReplacement{
			dep: deps.Dependency{URL: toolchain.UnobinModulePath}, local: abs,
		})
	}
	if len(replacements) > 0 {
		resolver = &replaceResolver{replacements: replacements, wrapped: resolver}
	}
	return resolver, nil
}

// WrapGoModuleReplaces wraps resolver with explicit Go module directory replacements.
func WrapGoModuleReplaces(
	resolver resolve.Resolver,
	replaceGoModules map[string]string,
) (resolve.Resolver, error) {
	if len(replaceGoModules) == 0 {
		return resolver, nil
	}
	replacements := make([]localReplacement, 0, len(replaceGoModules))
	for _, prefix := range slices.Sorted(maps.Keys(replaceGoModules)) {
		abs, err := filepath.Abs(replaceGoModules[prefix])
		if err != nil {
			return nil, err
		}
		replacements = append(replacements, localReplacement{
			dep:   deps.Dependency{URL: prefix},
			local: abs,
		})
	}
	return &replaceResolver{
		replacements:    replacements,
		wrapped:         resolver,
		matchModulePath: true,
	}, nil
}

// AbsReplacePath resolves a replace target to an absolute path; a relative
// path is taken relative to root.
func AbsReplacePath(root, path string) (string, error) {
	if filepath.IsAbs(path) {
		return filepath.Clean(path), nil
	}
	return filepath.Abs(filepath.Join(root, path))
}

func validateReplacementProject(dep deps.Dependency, path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return diagnostic.Context(fmt.Sprintf("replace %s", dep), err)
	}
	if !info.IsDir() {
		return fmt.Errorf("replace %s: %s is not a directory", dep, path)
	}
	ok, err := deps.HasProjectMarker(os.DirFS(path))
	if err != nil {
		return diagnostic.Context(fmt.Sprintf("replace %s", dep), err)
	}
	if !ok {
		return fmt.Errorf("replace %s: %s has no project.ub or go.mod", dep, path)
	}
	return nil
}

type replaceResolver struct {
	replacements    []localReplacement
	wrapped         resolve.Resolver
	matchModulePath bool
}

type localReplacement struct {
	dep   deps.Dependency
	local string
}

type localReplacementMatch struct {
	dep    deps.Dependency
	local  string
	suffix string
}

func (r *replaceResolver) Resolve(ref resolve.ImportRef) (*resolve.Source, error) {
	ri, ok := ref.(*resolve.RemoteImport)
	if !ok {
		return r.wrapped.Resolve(ref)
	}
	match, ok := r.match(ri)
	if !ok {
		return r.wrapped.Resolve(ref)
	}
	target := match.local
	if match.suffix != "" {
		target = filepath.Join(target, filepath.FromSlash(match.suffix))
	}
	info, err := os.Stat(target)
	if err != nil {
		return nil, diagnostic.Context(fmt.Sprintf("replace %s", match.dep), err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("replace %s: %s is not a directory", match.dep, target)
	}
	src := &resolve.Source{
		Commit:        "replace",
		Path:          target,
		FS:            os.DirFS(target),
		ProjectFS:     os.DirFS(match.local),
		ProjectPath:   match.local,
		ProjectSubdir: match.dep.Subdir,
		PackageSubdir: ri.Subdir,
	}
	if err := addReplacementModuleMetadata(src); err != nil {
		return nil, diagnostic.Context(fmt.Sprintf("replace %s", match.dep), err)
	}
	return src, nil
}

func (r *replaceResolver) CachedSource(
	ref *resolve.RemoteImport, commit string,
) (*resolve.Source, bool, error) {
	if ref != nil {
		if _, ok := r.match(ref); ok {
			src, err := r.Resolve(ref)
			return src, err == nil, err
		}
	}
	if cache, ok := r.wrapped.(cachedSourceResolver); ok {
		return cache.CachedSource(ref, commit)
	}
	return nil, false, nil
}

func addReplacementModuleMetadata(src *resolve.Source) error {
	marker, err := projectmarker.ClassifyRoot(src.ProjectFS)
	if err != nil {
		return err
	}
	if marker.Kind != projectmarker.Go {
		return nil
	}
	module, err := golibrary.ModuleSourceAt(src.Path)
	if err != nil {
		return err
	}
	suffix, err := filepath.Rel(module.Dir, src.Path)
	if err != nil {
		return err
	}
	src.ModuleRootPath = module.Dir
	src.ModulePath = module.Path
	src.GoImportPath = module.Path
	if suffix != "." {
		src.GoImportPath += "/" + filepath.ToSlash(suffix)
	}
	return nil
}

func (r *replaceResolver) match(ri *resolve.RemoteImport) (localReplacementMatch, bool) {
	if r.matchModulePath {
		return r.matchGoModule(ri)
	}
	pkg := deps.RemotePackage{URL: ri.URL, Subdir: ri.Subdir}
	projects := make([]deps.ProjectID, 0, len(r.replacements))
	locals := make(map[deps.Dependency]string, len(r.replacements))
	for _, repl := range r.replacements {
		project := deps.ProjectIDFromDependency(repl.dep)
		projects = append(projects, project)
		locals[repl.dep] = repl.local
	}
	owner, ok := deps.MostSpecificProject(projects, pkg)
	if !ok {
		return localReplacementMatch{}, false
	}
	suffix := ""
	if owner.PackageSubdir != "." {
		suffix = owner.PackageSubdir
	}
	dep := owner.Project.Dependency()
	return localReplacementMatch{dep: dep, local: locals[dep], suffix: suffix}, true
}

func (r *replaceResolver) matchGoModule(ri *resolve.RemoteImport) (localReplacementMatch, bool) {
	fullPath := ri.URL
	if ri.Subdir != "" {
		fullPath = ri.URL + "/" + ri.Subdir
	}
	var best localReplacement
	bestSuffix := ""
	found := false
	for _, repl := range r.replacements {
		prefix := repl.dep.URL
		var suffix string
		switch {
		case fullPath == prefix:
			suffix = ""
		case strings.HasPrefix(fullPath, prefix+"/"):
			suffix = strings.TrimPrefix(fullPath, prefix+"/")
		default:
			continue
		}
		if !found || len(prefix) > len(best.dep.URL) {
			best = repl
			bestSuffix = suffix
			found = true
		}
	}
	if !found {
		return localReplacementMatch{}, false
	}
	dep := best.dep
	if sub, ok := strings.CutPrefix(best.dep.URL, ri.URL+"/"); ok {
		dep = deps.Dependency{URL: ri.URL, Subdir: sub}
	}
	return localReplacementMatch{dep: dep, local: best.local, suffix: bestSuffix}, true
}
