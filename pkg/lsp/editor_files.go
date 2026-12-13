package lsp

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"

	"github.com/cloudboss/unobin/pkg/deps"
	"github.com/cloudboss/unobin/pkg/resolve"
)

type editorFiles struct {
	fs.FS
	projects *ProjectCache
	importer string
	files    map[string]*Document
}

func (c *ProjectCache) updateDocument(doc *Document, closed bool) []*Document {
	c.editMu.Lock()
	defer c.editMu.Unlock()
	path := filepath.Clean(doc.Path)
	delete(c.imports, path)
	var affected []*Document
	if closed {
		delete(c.documents, path)
	} else {
		c.documents[path] = doc
		affected = append(affected, doc)
	}
	if name := filepath.Base(path); name == deps.ProjectFileName || name == deps.ProjectLockFileName {
		dir := filepath.Dir(path)
		for file, other := range c.documents {
			if !isProjectConfigPath(file) && pathInDir(file, dir) {
				affected = append(affected, other)
			}
		}
	} else if resolve.IsUBSourceName(filepath.Base(path)) {
		dir := filepath.Dir(path)
		for importer, dirs := range c.imports {
			if dirs[dir] {
				affected = append(affected, c.documents[importer])
			}
		}
	}
	return affected
}

func (c *ProjectCache) projectUsesPath(file, path string) bool {
	if filepath.Ext(path) == ".ub" && !isProjectConfigPath(path) {
		return false
	}
	if isProjectConfigPath(path) && pathInDir(file, filepath.Dir(path)) {
		return true
	}
	for root, project := range c.projects {
		if !pathInDir(file, root) {
			continue
		}
		if pathInDir(path, root) || project.hasReplacementPath(path) {
			return true
		}
		for _, module := range project.GoModuleRoots {
			if pathInDir(path, module.Dir) {
				return true
			}
		}
	}
	return false
}

func (c *ProjectCache) affectedDocuments(paths []string) []*Document {
	c.editMu.Lock()
	defer c.editMu.Unlock()
	var affected []*Document
	for file, doc := range c.documents {
		for _, path := range paths {
			if file == path || c.imports[file][filepath.Dir(path)] || c.imports[file][path] ||
				filepath.Dir(file) == filepath.Dir(path) || c.projectUsesPath(file, path) {
				affected = append(affected, doc)
				break
			}
		}
	}
	return affected
}

func (c *ProjectCache) projectFiles(dir string) *editorFiles {
	view := &editorFiles{FS: os.DirFS(dir)}
	c.editMu.Lock()
	defer c.editMu.Unlock()
	for _, name := range []string{deps.ProjectFileName, deps.ProjectLockFileName} {
		if doc := c.documents[filepath.Join(dir, name)]; doc != nil {
			if view.files == nil {
				view.files = make(map[string]*Document)
			}
			view.files[name] = doc
		}
	}
	return view
}

func (c *ProjectCache) editorFiles(dir, importer string, base fs.FS) *editorFiles {
	view := &editorFiles{FS: base, projects: c, importer: importer}
	if c == nil {
		return view
	}
	c.editMu.Lock()
	defer c.editMu.Unlock()
	dir = filepath.Clean(dir)
	if c.documents[importer] != nil && filepath.Dir(importer) != dir {
		if c.imports[importer] == nil {
			c.imports[importer] = make(map[string]bool)
		}
		c.imports[importer][dir] = true
	}
	for path, doc := range c.documents {
		if filepath.Dir(path) != dir || !resolve.IsUBSourceName(filepath.Base(path)) ||
			isProjectConfigPath(path) {
			continue
		}
		if view.files == nil {
			view.files = make(map[string]*Document)
		}
		view.files[filepath.Base(path)] = doc
	}
	return view
}

func (f *editorFiles) LocalSourceFS(dir string) fs.FS {
	return f.projects.editorFiles(dir, f.importer, os.DirFS(dir))
}

func (f *editorFiles) ReadFile(name string) ([]byte, error) {
	if doc, ok := f.files[name]; ok {
		return []byte(doc.Text), nil
	}
	return fs.ReadFile(f.FS, name)
}

func (f *editorFiles) Glob(pattern string) ([]string, error) {
	names, err := fs.Glob(f.FS, pattern)
	if err != nil || len(f.files) == 0 {
		return names, err
	}
	for name := range f.files {
		match, err := path.Match(pattern, name)
		if err != nil {
			return nil, err
		}
		if match {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

func (r *ImportResolver) editorSource(src *resolve.Source) *resolve.Source {
	if r.projects == nil || src == nil || src.Path == "" {
		return src
	}
	out := *src
	out.FS = r.projects.editorFiles(src.Path, r.importer, src.FS)
	return &out
}
