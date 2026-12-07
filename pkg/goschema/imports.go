package goschema

import (
	"go/ast"
	"go/token"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/cloudboss/unobin/pkg/gopackage"
)

func buildImportMaps(
	files []*ast.File, target gopackage.Context, roots ...ModuleRoot,
) map[*ast.File]map[string]string {
	return buildImportMapsWithCache(files, target, nil, roots...)
}

func buildImportMapsWithCache(
	files []*ast.File, target gopackage.Context, names map[string]string, roots ...ModuleRoot,
) map[*ast.File]map[string]string {
	if names == nil {
		names = map[string]string{}
	}
	imports := make(map[*ast.File]map[string]string, len(files))
	for _, file := range files {
		imports[file] = buildImportMap(file, target, names, roots...)
	}
	return imports
}

func buildImportMap(
	file *ast.File, target gopackage.Context, names map[string]string, roots ...ModuleRoot,
) map[string]string {
	imports := make(map[string]string, len(file.Imports))
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		name := ""
		if spec.Name != nil {
			name = spec.Name.Name
			if name == "." || name == "_" {
				continue
			}
		} else {
			if cached, ok := names[importPath]; ok {
				name = cached
			} else {
				name = declaredImportName(importPath, target, roots)
				names[importPath] = name
			}
		}
		imports[name] = importPath
	}
	return imports
}

func declaredImportName(importPath string, target gopackage.Context, roots []ModuleRoot) string {
	var best ModuleRoot
	for _, root := range roots {
		if importPath != root.Path && !strings.HasPrefix(importPath, root.Path+"/") {
			continue
		}
		if len(root.Path) > len(best.Path) {
			best = root
		}
	}
	if best.Dir != "" {
		rel := strings.TrimPrefix(strings.TrimPrefix(importPath, best.Path), "/")
		dir := filepath.Join(best.Dir, filepath.FromSlash(rel))
		name, err := gopackage.PackageName(dir, target)
		if err == nil {
			return name
		}
	}
	return path.Base(importPath)
}

func (p *indexedPackage) importPathFor(alias string, pos token.Pos) string {
	for _, file := range p.files {
		if pos >= file.Pos() && pos <= file.End() {
			return p.imports[file][alias]
		}
	}
	return ""
}

func (w *walker) importPathFor(alias string, pos token.Pos) string {
	return w.pkg.importPathFor(alias, pos)
}
