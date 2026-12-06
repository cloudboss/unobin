package lsp

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	stdruntime "runtime"
	"strings"

	"github.com/cloudboss/unobin/pkg/asset"
	"github.com/cloudboss/unobin/pkg/compile"
	"github.com/cloudboss/unobin/pkg/deps"
	"github.com/cloudboss/unobin/pkg/goschema"
	"github.com/cloudboss/unobin/pkg/projectmarker"
	"github.com/cloudboss/unobin/pkg/resolve"
	"github.com/cloudboss/unobin/pkg/toolchain"
)

// Project holds cached LSP data for one project marker root.
type Project struct {
	Root          string
	Marker        projectmarker.Marker
	DepsProject   *deps.Project
	ProjectLock   *deps.ProjectLock
	Resolver      *ImportResolver
	GoSchemas     *compile.SchemaCache
	GoIndex       *goschema.SourceIndexCache
	GoModuleRoots []goschema.ModuleRoot
}

// ProjectCache stores project data by marker root.
type ProjectCache struct {
	workspaceRoot  string
	workspaceRoots []string
	projects       map[string]*Project
	remoteFactory  func() (cachedRemoteSource, error)
	schemaRoots    []goschema.ModuleRoot
	assetSets      map[string]*asset.Set
	analysisGate   chan struct{}
}

// NewProjectCache returns an empty project cache.
func NewProjectCache(workspaceRoot string) *ProjectCache {
	return newProjectCacheWithRemoteAndSchemaRoots(
		workspaceRoot,
		func() (cachedRemoteSource, error) { return resolve.NewRemoteResolver() },
		defaultSchemaRoots(),
	)
}

func newProjectCacheWithRemote(
	workspaceRoot string,
	remoteFactory func() (cachedRemoteSource, error),
) *ProjectCache {
	return newProjectCacheWithRemoteAndSchemaRoots(
		workspaceRoot,
		remoteFactory,
		defaultSchemaRoots(),
	)
}

func newProjectCacheWithSchemaRoots(
	workspaceRoot string,
	schemaRoots []goschema.ModuleRoot,
) *ProjectCache {
	return newProjectCacheWithRemoteAndSchemaRoots(
		workspaceRoot,
		func() (cachedRemoteSource, error) { return resolve.NewRemoteResolver() },
		schemaRoots,
	)
}

func newProjectCacheWithRemoteAndSchemaRoots(
	workspaceRoot string,
	remoteFactory func() (cachedRemoteSource, error),
	schemaRoots []goschema.ModuleRoot,
) *ProjectCache {
	cache := &ProjectCache{
		projects:      map[string]*Project{},
		remoteFactory: remoteFactory,
		schemaRoots:   uniqueModuleRoots(schemaRoots),
		assetSets:     map[string]*asset.Set{},
		analysisGate:  make(chan struct{}, 1),
	}
	cache.SetWorkspaceRoots(singleWorkspaceRoot(workspaceRoot))
	return cache
}

func (c *ProjectCache) nextRevision(roots []string) *ProjectCache {
	next := newProjectCacheWithRemoteAndSchemaRoots("", c.remoteFactory, c.schemaRoots)
	next.SetWorkspaceRoots(roots)
	return next
}

func (c *ProjectCache) acquireAnalysis(ctx context.Context) bool {
	if ctx.Err() != nil {
		return false
	}
	select {
	case c.analysisGate <- struct{}{}:
		if ctx.Err() != nil {
			c.releaseAnalysis()
			return false
		}
		return true
	case <-ctx.Done():
		return false
	}
}

func (c *ProjectCache) releaseAnalysis() {
	<-c.analysisGate
}

// SetWorkspaceRoots sets weak roots used for loose files without project markers.
func (c *ProjectCache) SetWorkspaceRoots(roots []string) {
	if c == nil {
		return
	}
	c.workspaceRoots = cleanWorkspaceRoots(roots)
	c.workspaceRoot = ""
	if len(c.workspaceRoots) > 0 {
		c.workspaceRoot = c.workspaceRoots[0]
	}
}

// ProjectForPath returns cached project data for path's nearest marker root.
func (c *ProjectCache) ProjectForPath(path string) (*Project, error) {
	root, marker, err := deps.FindProjectMarkerDir(path)
	if err != nil {
		weakRoot, ok := c.workspaceRootForPath(path)
		if !errors.Is(err, fs.ErrNotExist) || !ok {
			return nil, err
		}
		root = weakRoot
		marker = projectmarker.Marker{Kind: projectmarker.None}
	}
	root = filepath.Clean(root)
	if project, ok := c.projects[root]; ok {
		return project, nil
	}
	project, err := c.readProject(root, marker)
	if err != nil {
		return nil, err
	}
	c.projects[root] = project
	return project, nil
}

// InvalidatePath removes cached project data affected by a saved path.
func (c *ProjectCache) InvalidatePath(path string) {
	if c == nil {
		return
	}
	clear(c.assetSets)
	for root, project := range c.projects {
		if pathInDir(path, root) || project.hasReplacementPath(path) {
			delete(c.projects, root)
			continue
		}
		project.invalidateGoPath(path)
	}
}

func (c *ProjectCache) cachedAssetSet(key string) *asset.Set {
	if c == nil {
		return nil
	}
	return c.assetSets[key]
}

func (c *ProjectCache) cacheAssetSet(key string, set *asset.Set) {
	if c == nil || set == nil {
		return
	}
	c.assetSets[key] = set
}

func (c *ProjectCache) readProject(root string, marker projectmarker.Marker) (*Project, error) {
	var depProject *deps.Project
	var projectLock *deps.ProjectLock
	if marker.Kind == projectmarker.UB {
		var err error
		depProject, err = deps.ReadProject(os.DirFS(root))
		if err != nil {
			return nil, err
		}
		projectLock, err = deps.ReadProjectLock(os.DirFS(root))
		if errors.Is(err, fs.ErrNotExist) {
			projectLock = nil
		} else if err != nil {
			return nil, err
		}
	}
	remote, err := c.remoteFactory()
	if err != nil {
		return nil, err
	}
	roots := schemaRootsForProject(root, marker, c.schemaRoots)
	return &Project{
		Root:          root,
		Marker:        marker,
		DepsProject:   depProject,
		ProjectLock:   projectLock,
		Resolver:      NewImportResolver(root, depProject, projectLock, remote),
		GoSchemas:     compile.NewSchemaCache(roots...),
		GoIndex:       goschema.NewSourceIndexCache(roots...),
		GoModuleRoots: roots,
	}, nil
}

// EnsureGoModuleRoot adds the Go module root for source when it can be found.
func (p *Project) EnsureGoModuleRoot(source *resolve.Source) {
	root, ok := goModuleRootForSource(source)
	if !ok || p.hasGoModuleRoot(root) {
		return
	}
	p.GoModuleRoots = append(p.GoModuleRoots, root)
	p.GoSchemas = compile.NewSchemaCache(p.GoModuleRoots...)
	p.GoIndex = goschema.NewSourceIndexCache(p.GoModuleRoots...)
}

func (p *Project) hasGoModuleRoot(root goschema.ModuleRoot) bool {
	for _, existing := range p.GoModuleRoots {
		if existing.Path == root.Path && filepath.Clean(existing.Dir) == filepath.Clean(root.Dir) {
			return true
		}
	}
	return false
}

func (p *Project) hasReplacementPath(path string) bool {
	if p == nil || p.DepsProject == nil {
		return false
	}
	for _, repl := range p.DepsProject.Replace {
		dir := repl
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(p.Root, dir)
		}
		if pathInDir(path, dir) {
			return true
		}
	}
	return false
}

func (p *Project) invalidateGoPath(path string) {
	for _, root := range p.GoModuleRoots {
		if pathInDir(path, root.Dir) {
			p.GoSchemas = compile.NewSchemaCache(p.GoModuleRoots...)
			p.GoIndex = goschema.NewSourceIndexCache(p.GoModuleRoots...)
			return
		}
	}
}

func (c *ProjectCache) workspaceRootForPath(path string) (string, bool) {
	var best string
	for _, root := range c.workspaceRoots {
		if pathInDir(path, root) && len(root) > len(best) {
			best = root
		}
	}
	if best != "" {
		return best, true
	}
	return "", false
}

func singleWorkspaceRoot(root string) []string {
	if root == "" {
		return nil
	}
	return []string{root}
}

func cleanWorkspaceRoots(roots []string) []string {
	out := make([]string, 0, len(roots))
	seen := map[string]struct{}{}
	for _, root := range roots {
		if root == "" {
			continue
		}
		clean := filepath.Clean(root)
		if _, ok := seen[clean]; ok {
			continue
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}
	return out
}

func goModuleRootForSource(source *resolve.Source) (goschema.ModuleRoot, bool) {
	if source == nil {
		return goschema.ModuleRoot{}, false
	}
	if source.ModuleRootPath != "" && source.ModulePath != "" {
		return goschema.ModuleRoot{Path: source.ModulePath, Dir: source.ModuleRootPath}, true
	}
	if source.Path == "" {
		return goschema.ModuleRoot{}, false
	}
	root, marker, err := deps.FindProjectMarkerDir(source.Path)
	if err != nil || marker.Kind != projectmarker.Go || marker.ModulePath == "" {
		return goschema.ModuleRoot{}, false
	}
	return goschema.ModuleRoot{Path: marker.ModulePath, Dir: root}, true
}

func schemaRootsForProject(
	root string,
	marker projectmarker.Marker,
	base []goschema.ModuleRoot,
) []goschema.ModuleRoot {
	roots := append([]goschema.ModuleRoot(nil), base...)
	if marker.Kind == projectmarker.Go && marker.ModulePath != "" {
		roots = append(roots, goschema.ModuleRoot{Path: marker.ModulePath, Dir: root})
	}
	return uniqueModuleRoots(roots)
}

func defaultSchemaRoots() []goschema.ModuleRoot {
	root, ok := currentUnobinModuleRoot()
	if !ok {
		return nil
	}
	return []goschema.ModuleRoot{root}
}

func currentUnobinModuleRoot() (goschema.ModuleRoot, bool) {
	_, file, _, ok := stdruntime.Caller(0)
	if !ok {
		return goschema.ModuleRoot{}, false
	}
	root, marker, err := deps.FindProjectMarkerDir(file)
	if err != nil || marker.Kind != projectmarker.Go ||
		marker.ModulePath != toolchain.UnobinModulePath {
		return goschema.ModuleRoot{}, false
	}
	return goschema.ModuleRoot{Path: marker.ModulePath, Dir: root}, true
}

func uniqueModuleRoots(roots []goschema.ModuleRoot) []goschema.ModuleRoot {
	out := make([]goschema.ModuleRoot, 0, len(roots))
	seen := map[goschema.ModuleRoot]struct{}{}
	for _, root := range roots {
		if root.Path == "" || root.Dir == "" {
			continue
		}
		root.Dir = filepath.Clean(root.Dir)
		if _, ok := seen[root]; ok {
			continue
		}
		seen[root] = struct{}{}
		out = append(out, root)
	}
	return out
}

func pathInDir(path string, root string) bool {
	pathAbs, err := filepath.Abs(path)
	if err != nil {
		pathAbs = filepath.Clean(path)
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		rootAbs = filepath.Clean(root)
	}
	rel, err := filepath.Rel(rootAbs, pathAbs)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}
