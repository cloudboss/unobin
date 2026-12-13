package lsp

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	stdruntime "runtime"
	"strings"
	"sync"

	"golang.org/x/mod/module"

	"github.com/cloudboss/unobin/pkg/asset"
	"github.com/cloudboss/unobin/pkg/deps"
	"github.com/cloudboss/unobin/pkg/goschema"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
	"github.com/cloudboss/unobin/pkg/libraryapi"
	"github.com/cloudboss/unobin/pkg/projectmarker"
	"github.com/cloudboss/unobin/pkg/resolve"
)

// Project holds cached LSP data for one project marker root.
type Project struct {
	Root          string
	Marker        projectmarker.Marker
	DepsProject   *deps.Project
	ProjectLock   *deps.ProjectLock
	openMetadata  map[string]*Document
	versions      map[string]string
	Resolver      *ImportResolver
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
	compositeDirs  map[string]compositeDirectory
	analysisGate   chan struct{}
	editMu         sync.Mutex
	documents      map[string]*Document
	imports        map[string]map[string]bool
}

type compositeDirectory struct {
	documents map[string]*Document
	files     []parsedCompositeFile
}

type parsedCompositeFile struct {
	path string
	text string
	file *syntax.File
}

const (
	maxCachedAssetSets     = 64
	maxCachedProjects      = 64
	maxCachedCompositeDirs = 128
)

// NewProjectCache returns an empty project cache.
func NewProjectCache(workspaceRoot string) *ProjectCache {
	return newProjectCacheWithVersion(workspaceRoot, "")
}

func newProjectCacheWithVersion(workspaceRoot, version string) *ProjectCache {
	return newProjectCacheWithRemoteAndSchemaRoots(
		workspaceRoot,
		func() (cachedRemoteSource, error) { return resolve.NewRemoteResolver() },
		defaultSchemaRootsForVersion(version),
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
		compositeDirs: map[string]compositeDirectory{},
		analysisGate:  make(chan struct{}, 1),
		documents:     make(map[string]*Document),
		imports:       make(map[string]map[string]bool),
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

func (c *ProjectCache) classifyProjectWithFiles(
	dir string,
) (*editorFiles, projectmarker.Marker, error) {
	files := c.projectFiles(dir)
	_, open := files.files[deps.ProjectFileName]
	marker, err := projectmarker.ClassifyWithOpenProject(files, ".", open)
	return files, marker, err
}

func (c *ProjectCache) classifyProject(dir string) (projectmarker.Marker, error) {
	if c == nil {
		return projectmarker.ClassifyDir(dir)
	}
	_, marker, err := c.classifyProjectWithFiles(dir)
	return marker, err
}

// ProjectForPath returns cached project data for path's nearest marker root.
func (c *ProjectCache) ProjectForPath(path string) (*Project, error) {
	var files *editorFiles
	classify := func(dir string) (projectmarker.Marker, error) {
		var marker projectmarker.Marker
		var err error
		files, marker, err = c.classifyProjectWithFiles(dir)
		return marker, err
	}
	root, marker, err := deps.FindProjectMarkerDirWith(path, classify)
	if err != nil {
		weakRoot, ok := c.workspaceRootForPath(path)
		if !errors.Is(err, fs.ErrNotExist) || !ok {
			return nil, err
		}
		root = weakRoot
		files = c.projectFiles(root)
		marker = projectmarker.Marker{Kind: projectmarker.None}
	}
	root = filepath.Clean(root)
	if project := c.projects[root]; project != nil && project.Marker == marker &&
		maps.Equal(project.openMetadata, files.files) {
		return project, nil
	}
	project, err := c.readProject(root, marker, files)
	if err != nil {
		return nil, err
	}
	if len(c.projects) >= maxCachedProjects {
		clear(c.projects)
	}
	c.projects[root] = project
	return project, nil
}

// InvalidatePath removes cached project data affected by a saved path.
func (c *ProjectCache) InvalidatePath(path string) {
	if c == nil {
		return
	}
	clean := filepath.Clean(path)
	clear(c.assetSets)
	c.invalidateCompositeDir(clean)
	isConfig := isProjectConfigPath(clean)
	isGo := isGoSourcePath(clean)
	isDir := isDirPath(clean)
	for root, project := range c.projects {
		inProject := pathInDir(clean, root) || project.hasReplacementPath(clean)
		if inProject && (isConfig || isGo || isDir) {
			delete(c.projects, root)
			continue
		}
		if isGo || isConfig || isDir {
			project.invalidateGoPath(clean)
		}
	}
}

func (c *ProjectCache) invalidateCompositeDir(path string) {
	if len(c.compositeDirs) == 0 {
		return
	}
	delete(c.compositeDirs, path)
	delete(c.compositeDirs, filepath.Dir(path))
	for dir := range c.compositeDirs {
		if pathInDir(dir, path) {
			delete(c.compositeDirs, dir)
		}
	}
}

func (c *ProjectCache) compositeFiles(dir string) ([]parsedCompositeFile, error) {
	if dir == "" {
		return nil, nil
	}
	clean := filepath.Clean(dir)
	filesys := c.editorFiles(clean, "", os.DirFS(clean))
	var previous map[string]parsedCompositeFile
	if c != nil {
		if cached, ok := c.compositeDirs[clean]; ok {
			if maps.Equal(cached.documents, filesys.files) {
				return cached.files, nil
			}
			previous = make(map[string]parsedCompositeFile, len(cached.files))
			for _, file := range cached.files {
				name := filepath.Base(file.path)
				if cached.documents[name] == filesys.files[name] {
					previous[name] = file
				}
			}
		}
	}
	matches, err := resolve.ListUBSourceFiles(filesys)
	if err != nil {
		return nil, err
	}
	files := make([]parsedCompositeFile, 0, len(matches))
	for _, name := range matches {
		if parsed, ok := previous[name]; ok {
			files = append(files, parsed)
			continue
		}
		path := filepath.Join(clean, name)
		text, err := fs.ReadFile(filesys, name)
		if err != nil {
			return nil, err
		}
		file, err := syntax.ParseSource(path, text)
		if err != nil || file.Library == nil {
			continue
		}
		files = append(files, parsedCompositeFile{
			path: path,
			text: string(text),
			file: file,
		})
	}
	if c != nil {
		if c.compositeDirs == nil {
			c.compositeDirs = map[string]compositeDirectory{}
		}
		if len(c.compositeDirs) >= maxCachedCompositeDirs {
			clear(c.compositeDirs)
		}
		c.compositeDirs[clean] = compositeDirectory{documents: filesys.files, files: files}
	}
	return files, nil
}

func (c *ProjectCache) discardDocumentAssets(path string) {
	clean := filepath.Clean(path)
	for key := range c.assetSets {
		doc, _, _ := strings.Cut(key, "\x00")
		if doc == clean {
			delete(c.assetSets, key)
		}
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
	docPrefix, _, _ := strings.Cut(key, "\x00")
	c.discardDocumentAssets(docPrefix)
	if len(c.assetSets) >= maxCachedAssetSets {
		clear(c.assetSets)
	}
	c.assetSets[key] = set
}

func (c *ProjectCache) readProject(
	root string, marker projectmarker.Marker, files *editorFiles,
) (*Project, error) {
	inputs := &deps.SourceInputs{}
	if marker.Kind == projectmarker.UB {
		var err error
		inputs, err = deps.ReadSourceInputs(files, false, nil)
		if err != nil {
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
		DepsProject:   inputs.Project,
		ProjectLock:   inputs.Lock,
		openMetadata:  files.files,
		versions:      inputs.Versions,
		Resolver:      NewImportResolver(root, inputs.Project, inputs.Lock, remote),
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
	if p.GoIndex == nil {
		p.GoIndex = goschema.NewSourceIndexCache(p.GoModuleRoots...)
		return
	}
	p.GoIndex.AddRoots(root)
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

func (p *Project) invalidateGoPath(path string) bool {
	for _, root := range p.GoModuleRoots {
		if pathInDir(path, root.Dir) {
			p.GoIndex = goschema.NewSourceIndexCache(p.GoModuleRoots...)
			return true
		}
	}
	return false
}

func isProjectConfigPath(path string) bool {
	switch filepath.Base(path) {
	case deps.ProjectFileName, deps.ProjectLockFileName, "go.mod", "go.sum", "go.work":
		return true
	}
	return false
}

func isGoSourcePath(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".go", ".s", ".c", ".cc", ".cpp", ".cxx", ".h", ".hh", ".hpp", ".hxx":
		return true
	}
	return false
}

func isDirPath(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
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
	return defaultSchemaRootsForVersion("")
}

func defaultSchemaRootsForVersion(version string) []goschema.ModuleRoot {
	if root, ok := currentUnobinModuleRoot(); ok {
		return []goschema.ModuleRoot{root}
	}
	if root, ok := cachedUnobinModuleRoot(version); ok {
		return []goschema.ModuleRoot{root}
	}
	return nil
}

func cachedUnobinModuleRoot(version string) (goschema.ModuleRoot, bool) {
	version = strings.TrimSuffix(version, "+dirty")
	if version == "" || version == "dev" {
		return goschema.ModuleRoot{}, false
	}
	escapedPath, err := module.EscapePath(libraryapi.UnobinModulePath)
	if err != nil {
		return goschema.ModuleRoot{}, false
	}
	escapedVersion, err := module.EscapeVersion(version)
	if err != nil {
		return goschema.ModuleRoot{}, false
	}
	cache := lspGoModCacheDir()
	if cache == "" {
		return goschema.ModuleRoot{}, false
	}
	dir := filepath.Join(cache, filepath.FromSlash(escapedPath)+"@"+escapedVersion)
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return goschema.ModuleRoot{}, false
	}
	return goschema.ModuleRoot{Path: libraryapi.UnobinModulePath, Dir: dir}, true
}

func lspGoModCacheDir() string {
	if v := os.Getenv("GOMODCACHE"); v != "" {
		return v
	}
	if v := os.Getenv("GOPATH"); v != "" {
		first := strings.Split(v, string(os.PathListSeparator))[0]
		return filepath.Join(first, "pkg", "mod")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, "go", "pkg", "mod")
}

func currentUnobinModuleRoot() (goschema.ModuleRoot, bool) {
	_, file, _, ok := stdruntime.Caller(0)
	if !ok || !filepath.IsAbs(file) {
		return goschema.ModuleRoot{}, false
	}
	root, marker, err := deps.FindProjectMarkerDir(file)
	if err != nil || marker.Kind != projectmarker.Go ||
		marker.ModulePath != libraryapi.UnobinModulePath {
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
