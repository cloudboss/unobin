package resolve

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/cloudboss/unobin/pkg/git"
	"github.com/cloudboss/unobin/pkg/projectmarker"
	"golang.org/x/mod/semver"
)

// RemoteResolver resolves *RemoteImport refs by fetching the named
// git repo at the requested constraint, caching the working tree
// under CacheRoot, and exposing the requested subdir as a Source.
//
// CacheRoot is the directory holding `imports/<host>/<path>/<commit>/`.
// `NewRemoteResolver` defaults it to `<user-cache-dir>/unobin`.
type RemoteResolver struct {
	CacheRoot string
}

// NewRemoteResolver returns a RemoteResolver with CacheRoot set to
// UNOBIN_CACHE_ROOT when present, otherwise the user's cache directory
// joined with `unobin`.
func NewRemoteResolver() (*RemoteResolver, error) {
	if cacheRoot := os.Getenv("UNOBIN_CACHE_ROOT"); cacheRoot != "" {
		return &RemoteResolver{CacheRoot: cacheRoot}, nil
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return nil, err
	}
	return &RemoteResolver{CacheRoot: filepath.Join(cache, "unobin")}, nil
}

// GitRef returns the first git ref used to fetch ref.
func GitRef(ref *RemoteImport) string {
	refs := gitRefs(ref)
	if len(refs) == 0 {
		return ""
	}
	return refs[0]
}

func gitRefs(ref *RemoteImport) []string {
	if ref == nil {
		return []string{""}
	}
	version := ref.Version
	projectSubdir := remoteProjectSubdir(ref)
	base, ok := unprefixedVersion(projectSubdir, version)
	if !ok {
		return []string{version}
	}
	return []string{projectTag(projectSubdir, base)}
}

func unprefixedVersion(subdir, version string) (string, bool) {
	if semver.IsValid(version) {
		return version, true
	}
	if subdir == "" {
		return "", false
	}
	trimmed, ok := strings.CutPrefix(version, subdir+"/")
	if ok && semver.IsValid(trimmed) {
		return trimmed, true
	}
	return "", false
}

func projectTag(subdir, version string) string {
	if subdir == "" {
		return version
	}
	return subdir + "/" + version
}

func remoteProjectSubdir(ref *RemoteImport) string {
	if ref.ProjectSubdir != "" || ref.PackageSubdir != "" {
		return ref.ProjectSubdir
	}
	return ref.Subdir
}

func remotePackageSubdir(ref *RemoteImport) string {
	if ref.ProjectSubdir != "" || ref.PackageSubdir != "" {
		return ref.PackageSubdir
	}
	return ref.Subdir
}

// Resolve fetches the repo named by ref, caches it, and returns a
// Source rooted at the import's subdir, with FS and Commit always set.
// A UB library also gets its content Hash set for project-lock integrity.
func (r *RemoteResolver) Resolve(ref ImportRef) (*Source, error) {
	ri, ok := ref.(*RemoteImport)
	if !ok {
		return nil, fmt.Errorf("remote resolver cannot handle %T", ref)
	}
	if err := validateRemoteImportPaths(ri); err != nil {
		return nil, err
	}
	ctx := context.Background()

	cloneURL := WithDefaultScheme(ri.URL)
	gitRef, commit, err := resolveRemoteRef(ctx, cloneURL, gitRefs(ri))
	if err != nil {
		return nil, err
	}
	if err := validateRemoteCacheKey(ri.URL, commit); err != nil {
		return nil, err
	}

	dir := r.cacheDir(ri.URL, commit)
	if !dirExists(dir) {
		if err := r.fetchInto(ctx, cloneURL, gitRef, commit, dir); err != nil {
			return nil, err
		}
	}

	return sourceFromRemoteCache(ri, commit, dir)
}

// CachedSource returns source data for an existing cached commit without contacting git.
func (r *RemoteResolver) CachedSource(ref *RemoteImport, commit string) (*Source, bool, error) {
	if ref == nil {
		return nil, false, fmt.Errorf("remote import is nil")
	}
	if err := validateRemoteImportPaths(ref); err != nil {
		return nil, false, err
	}
	if err := validateRemoteCacheKey(ref.URL, commit); err != nil {
		return nil, false, err
	}
	dir := r.cacheDir(ref.URL, commit)
	if !dirExists(dir) {
		return nil, false, nil
	}
	src, err := sourceFromRemoteCache(ref, commit, dir)
	if err != nil {
		return nil, true, err
	}
	return src, true, nil
}

func validateRemoteImportPaths(ref *RemoteImport) error {
	if err := validateRemoteURLPath(ref.URL); err != nil {
		return err
	}
	if err := validateRemoteSubdir(ref.URL, remoteProjectSubdir(ref), "project subdir"); err != nil {
		return err
	}
	return validateRemoteSubdir(ref.URL, remotePackageSubdir(ref), "package subdir")
}

func validateRemoteURLPath(url string) error {
	norm := normalizeURL(url)
	if norm == "" {
		return fmt.Errorf("remote import: empty repo URL")
	}
	if strings.ContainsRune(norm, '\\') {
		return fmt.Errorf("remote import %q: invalid repo URL", url)
	}
	for seg := range strings.SplitSeq(norm, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("remote import %q: invalid path segment %q in repo URL", url, seg)
		}
		if strings.HasPrefix(seg, ".") {
			return fmt.Errorf("remote import %q: hidden path segment %q in repo URL", url, seg)
		}
	}
	return nil
}

func validateRemoteCacheKey(url, commit string) error {
	if err := validateRemoteURLPath(url); err != nil {
		return err
	}
	if commit == "" || commit == "." || commit == ".." ||
		strings.ContainsAny(commit, `/\`) {
		return fmt.Errorf("remote import %q: invalid commit %q", url, commit)
	}
	return nil
}

func validateRemoteSubdir(raw, subdir, label string) error {
	if subdir == "" {
		return nil
	}
	if strings.ContainsRune(subdir, '\\') {
		return fmt.Errorf("remote import %q: invalid %s %q", raw, label, subdir)
	}
	return validateRemoteSegments(raw, subdir, label)
}

func sourceFromRemoteCache(ref *RemoteImport, commit, dir string) (*Source, error) {
	if err := validateRemoteImportPaths(ref); err != nil {
		return nil, err
	}
	projectSubdir := remoteProjectSubdir(ref)
	packageSubdir := remotePackageSubdir(ref)

	projectPath := dir
	if projectSubdir != "" {
		projectPath = filepath.Join(dir, projectSubdir)
	}
	subdirPath := dir
	if packageSubdir != "" {
		subdirPath = filepath.Join(dir, packageSubdir)
	}

	src := &Source{
		Commit:        commit,
		Path:          subdirPath,
		FS:            os.DirFS(subdirPath),
		ProjectFS:     os.DirFS(projectPath),
		ProjectPath:   projectPath,
		ProjectSubdir: projectSubdir,
		PackageSubdir: packageSubdir,
	}
	if err := addGoModuleMetadata(src); err != nil {
		return nil, err
	}
	return src, nil
}

func addGoModuleMetadata(src *Source) error {
	marker, err := projectmarker.ClassifyRoot(src.ProjectFS)
	if err != nil {
		return err
	}
	if marker.Kind != projectmarker.Go {
		return nil
	}
	relSubdir, err := packageSubdirInProject(src.ProjectSubdir, src.PackageSubdir)
	if err != nil {
		return err
	}
	src.ModuleRootPath = src.ProjectPath
	src.ModulePath = marker.ModulePath
	src.GoImportPath = goImportPath(marker.ModulePath, relSubdir)
	return nil
}

func packageSubdirInProject(projectSubdir, packageSubdir string) (string, error) {
	if projectSubdir == "" {
		return packageSubdir, nil
	}
	if packageSubdir == projectSubdir {
		return "", nil
	}
	prefix := projectSubdir + "/"
	if suffix, ok := strings.CutPrefix(packageSubdir, prefix); ok {
		return suffix, nil
	}
	return "", fmt.Errorf(
		"package subdir %q is outside project subdir %q",
		packageSubdir, projectSubdir,
	)
}

func goImportPath(modulePath, packageSubdir string) string {
	if packageSubdir == "" || packageSubdir == "." {
		return modulePath
	}
	return modulePath + "/" + packageSubdir
}

func resolveRemoteRef(ctx context.Context, url string, refs []string) (string, string, error) {
	var errs []error
	for _, ref := range refs {
		commit, err := git.LsRemote(ctx, url, ref)
		if err == nil {
			return ref, commit, nil
		}
		errs = append(errs, err)
	}
	return "", "", errors.Join(errs...)
}

func (r *RemoteResolver) fetchInto(
	ctx context.Context, url, ref, expectedCommit, dir string,
) error {
	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(parent, filepath.Base(dir)+".tmp-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(stage) }()
	tmp := filepath.Join(stage, "repo")
	clonedCommit, err := git.Clone(ctx, url, ref, tmp)
	if err != nil {
		return err
	}
	if expectedCommit != "" && clonedCommit != expectedCommit {
		return fmt.Errorf(
			"remote import %q ref %q moved during fetch: expected %s, got %s",
			url, ref, expectedCommit, clonedCommit,
		)
	}
	if err := os.Rename(tmp, dir); err != nil {
		if dirExists(dir) {
			return nil
		}
		return err
	}
	return nil
}

func (r *RemoteResolver) cacheDir(url, commit string) string {
	return filepath.Join(r.ImportsDir(), normalizeURL(url), commit)
}

// ImportsDir is the directory holding cached import sources, a sibling of
// the toolchain cache under CacheRoot.
func (r *RemoteResolver) ImportsDir() string {
	return filepath.Join(r.CacheRoot, "imports")
}

// CleanImports removes the cached import sources and returns the directory
// that was removed. It is a no-op when nothing is cached.
func (r *RemoteResolver) CleanImports() (string, error) {
	dir := r.ImportsDir()
	if err := os.RemoveAll(dir); err != nil {
		return "", err
	}
	return dir, nil
}

func dirExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

// WithDefaultScheme prepends `https://` to a bare URL like
// `github.com/owner/repo` so go-git knows to fetch it over HTTPS.
// URLs that already include a scheme (`https://`, `http://`, `ssh://`,
// `file://`, ...) or look like SCP-style ssh (`user@host:path`) or
// look like a filesystem path are left alone.
func WithDefaultScheme(url string) string {
	if strings.Contains(url, "://") {
		return url
	}
	if strings.HasPrefix(url, "/") || strings.HasPrefix(url, ".") {
		return url
	}
	if _, after, ok := strings.Cut(url, "@"); ok {
		if strings.Contains(after, ":") {
			return url
		}
	}
	return "https://" + url
}

func normalizeURL(url string) string {
	u := url
	if _, after, ok := strings.Cut(u, "://"); ok {
		u = after
	}
	if _, after, ok := strings.Cut(u, "@"); ok {
		if before, rest, ok := strings.Cut(after, ":"); ok {
			u = before + "/" + rest
		}
	}
	return strings.Trim(u, "/")
}
