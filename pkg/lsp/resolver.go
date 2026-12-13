package lsp

import (
	"fmt"
	"io/fs"
	"path/filepath"

	"github.com/cloudboss/unobin/pkg/deps"
	"github.com/cloudboss/unobin/pkg/resolve"
)

type cachedRemoteSource interface {
	CachedSource(ref *resolve.RemoteImport, commit string) (*resolve.Source, bool, error)
}

// ImportResolver resolves LSP imports without network access.
type ImportResolver struct {
	root     string
	project  *deps.Project
	lock     *deps.ProjectLock
	local    *resolve.LocalResolver
	remote   cachedRemoteSource
	projects *ProjectCache
	importer string
}

// NewImportResolver returns an import resolver for one project root.
func NewImportResolver(
	root string,
	project *deps.Project,
	lock *deps.ProjectLock,
	remote cachedRemoteSource,
) *ImportResolver {
	return &ImportResolver{
		root:    root,
		project: project,
		lock:    lock,
		local:   resolve.NewLocalResolver(root),
		remote:  remote,
	}
}

// Resolve resolves ref or returns an error when no cached source exists.
func (r *ImportResolver) Resolve(ref resolve.ImportRef) (*resolve.Source, error) {
	src, ok, err := r.ResolveNoFetch(ref)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("import source is not cached: %w", fs.ErrNotExist)
	}
	return src, nil
}

func (r *ImportResolver) localResolver() *resolve.LocalResolver {
	if r.projects == nil {
		return r.local
	}
	local := *r.local
	local.ClassifyProject = r.projects.classifyProject
	return &local
}

// ResolveNoFetch resolves ref from local files or cached remote data only.
func (r *ImportResolver) ResolveNoFetch(
	ref resolve.ImportRef,
) (*resolve.Source, bool, error) {
	switch v := ref.(type) {
	case *resolve.LocalImport:
		if r.projects != nil && r.importer != "" && !filepath.IsAbs(v.Path) {
			r.projects.recordImportDir(r.importer, filepath.Join(r.local.Root, v.Path))
		}
		src, err := r.localResolver().Resolve(v)
		if err != nil {
			return nil, false, err
		}
		return r.editorSource(src), true, nil
	case *resolve.RemoteImport:
		if src, ok, err := r.resolveReplacement(v); ok || err != nil {
			return src, ok, err
		}
		return r.resolveCachedRemote(v)
	default:
		return nil, false, fmt.Errorf("unsupported import ref %T", ref)
	}
}

// ResolveNoFetchFrom resolves local refs from the declaring source and other
// refs from cached project data.
func (r *ImportResolver) ResolveNoFetchFrom(
	ref resolve.ImportRef,
	parent *resolve.Source,
) (*resolve.Source, bool, error) {
	if _, ok := ref.(*resolve.LocalImport); !ok {
		return r.ResolveNoFetch(ref)
	}
	src, err := r.localResolver().ResolveFrom(ref, parent)
	if err != nil {
		return nil, false, err
	}
	return r.editorSource(src), true, nil
}

func (r *ImportResolver) resolveReplacement(
	ref *resolve.RemoteImport,
) (*resolve.Source, bool, error) {
	if r.project == nil || len(r.project.Replace) == 0 {
		return nil, false, nil
	}
	dep := deps.Dependency{URL: ref.URL, Subdir: ref.Subdir}
	replacement, ok := deps.ReplacementFor(r.project.Replace, dep)
	if !ok {
		return nil, false, nil
	}
	path := replacement.Path
	if !filepath.IsAbs(path) {
		path = filepath.Join(r.root, path)
	}
	if replacement.Suffix != "" {
		path = filepath.Join(path, replacement.Suffix)
	}
	local := resolve.NewLocalResolver(path)
	if r.projects != nil {
		local.ClassifyProject = r.projects.classifyProject
	}
	src, err := local.Resolve(&resolve.LocalImport{Path: "."})
	if err != nil {
		return nil, false, err
	}
	return r.editorSource(src), true, nil
}

func (r *ImportResolver) resolveCachedRemote(
	ref *resolve.RemoteImport,
) (*resolve.Source, bool, error) {
	if r.lock == nil || r.remote == nil {
		return nil, false, nil
	}
	owner, entry, ok := cachedProjectLockOwner(r.lock, ref)
	if !ok {
		return nil, false, nil
	}
	cachedRef := *ref
	cachedRef.ProjectSubdir = owner.Project.Subdir
	cachedRef.PackageSubdir = ref.Subdir
	cachedRef.Version = entry.Version
	src, found, err := r.remote.CachedSource(&cachedRef, entry.Commit)
	return r.editorSource(src), found, err
}

func cachedProjectLockOwner(
	lock *deps.ProjectLock,
	ref *resolve.RemoteImport,
) (deps.PackageOwner, *deps.ProjectLockDep, bool) {
	projects := make([]deps.ProjectID, 0, len(lock.Deps))
	entries := make(map[deps.Dependency]*deps.ProjectLockDep, len(lock.Deps))
	for id, entry := range lock.Deps {
		dep, err := deps.ParseDependency(id)
		if err != nil {
			continue
		}
		project := deps.ProjectIDFromDependency(dep)
		projects = append(projects, project)
		entries[dep] = entry
	}
	owner, ok := deps.MostSpecificProject(projects, deps.RemotePackage{
		URL:    ref.URL,
		Subdir: ref.Subdir,
	})
	if !ok {
		return deps.PackageOwner{}, nil, false
	}
	entry := entries[owner.Project.Dependency()]
	return owner, entry, entry != nil
}
