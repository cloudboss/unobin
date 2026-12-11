package lsp

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/cloudboss/unobin/pkg/goschema"
	"github.com/cloudboss/unobin/pkg/lang/parse"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
	"github.com/cloudboss/unobin/pkg/lsp/protocol"
	"github.com/cloudboss/unobin/pkg/resolve"
	"github.com/cloudboss/unobin/pkg/runtime"
)

// DefinitionForText resolves a go-to-definition request.
func DefinitionForText(
	path string,
	text string,
	pos protocol.Position,
	projects *ProjectCache,
) ([]protocol.Location, *protocol.ResponseError) {
	return definitionForText(path, text, pos, projects, nil)
}

func definitionForText(
	path string,
	text string,
	pos protocol.Position,
	projects *ProjectCache,
	analysis *documentAnalysis,
) ([]protocol.Location, *protocol.ResponseError) {
	offset, ok := lspToOffsetWithLines(text, analysis.lineInfo(text), pos)
	if !ok {
		return nil, protocol.InvalidParams("invalid document position")
	}
	file, err := analysis.syntaxFile(path, text)
	if err != nil {
		return []protocol.Location{}, nil
	}
	if projects == nil {
		projects = NewProjectCache("")
	}
	body, hasScope := definitionBodyForOffset(file, offset)
	decls := analysis.declarationsFor(body)
	if hasScope {
		locations, found, err := definitionAtOffset(
			path, text, offset, body, decls, projects,
		)
		if found || err != nil {
			if err != nil {
				return nil, protocol.InternalError(err)
			}
			return locations, nil
		}
	}
	tok := tokenAtOffset(text, offset)
	if tok.text == "" {
		return []protocol.Location{}, nil
	}
	locations, err := definitionForToken(path, text, offset, tok.text, decls, projects)
	if err != nil {
		return nil, protocol.InternalError(err)
	}
	return locations, nil
}

type definitionToken struct {
	text  string
	start int
	end   int
}

type definitionDecls struct {
	analysis *bodyAnalysis
	assets   map[string]syntax.AssetDecl
	inputs   map[string]syntax.InputDecl
	locals   map[string]syntax.LocalDecl
	imports  map[string]syntax.ImportDecl
	nodes    map[syntax.NodeKind]map[string]syntax.NodeDecl
}

type definitionTarget struct {
	path string
	text string
	span parse.Span
}

type resolvedImport struct {
	project  *Project
	source   *resolve.Source
	found    bool
	sourceOK bool
	schema   *runtime.LibrarySchema
}

func definitionBodyForOffset(file *syntax.File, offset int) (*syntax.FactoryBody, bool) {
	if file == nil {
		return nil, false
	}
	if file.Factory != nil {
		return &file.Factory.Body, true
	}
	if file.Library != nil {
		for i := range file.Library.Exports {
			composite := &file.Library.Exports[i]
			if spanContainsOffset(composite.S, offset) ||
				spanContainsOffset(composite.Body.S, offset) {
				return &composite.Body, true
			}
		}
		if len(file.Library.Exports) == 1 {
			return &file.Library.Exports[0].Body, true
		}
	}
	return nil, false
}

func definitionDeclsForBody(body *syntax.FactoryBody) definitionDecls {
	decls := definitionDecls{
		assets:  map[string]syntax.AssetDecl{},
		inputs:  map[string]syntax.InputDecl{},
		locals:  map[string]syntax.LocalDecl{},
		imports: map[string]syntax.ImportDecl{},
		nodes: map[syntax.NodeKind]map[string]syntax.NodeDecl{
			syntax.NodeResource:   {},
			syntax.NodeDataSource: {},
			syntax.NodeAction:     {},
		},
	}
	if body == nil {
		return decls
	}
	for _, item := range body.Assets {
		decls.assets[item.Name.Name] = item
	}
	for _, input := range body.Inputs {
		decls.inputs[input.Name.Name] = input
	}
	for _, local := range body.Locals {
		decls.locals[local.Name.Name] = local
	}
	for _, imp := range body.Imports {
		decls.imports[imp.Alias.Name] = imp
	}
	for _, node := range body.Resources {
		decls.nodes[syntax.NodeResource][node.Name.Name] = node
	}
	for _, node := range body.Data {
		decls.nodes[syntax.NodeDataSource][node.Name.Name] = node
	}
	for _, node := range body.Actions {
		decls.nodes[syntax.NodeAction][node.Name.Name] = node
	}
	return decls
}

func definitionAtOffset(
	path string,
	text string,
	offset int,
	body *syntax.FactoryBody,
	decls definitionDecls,
	projects *ProjectCache,
) ([]protocol.Location, bool, error) {
	if body == nil {
		return nil, false, nil
	}
	for _, imp := range body.Imports {
		if identContainsOffset(text, imp.Alias, offset) {
			return goImportAliasDefinition(path, imp.Alias.Name, decls, projects)
		}
	}
	if locations, found, err := libraryConfigTypeDefinition(
		path, text, offset, body.Inputs, decls, projects,
	); found || err != nil {
		return locations, found, err
	}
	if locations, found, err := libraryConfigInputDefinition(
		path, text, offset, body.Inputs, decls, projects,
	); found || err != nil {
		return locations, found, err
	}
	for _, cfg := range body.LibraryConfigs {
		if identContainsOffset(text, cfg.Alias, offset) {
			return goConfigTypeDefinition(path, cfg.Alias.Name, decls, projects)
		}
		obj, ok := cfg.Value.(*parse.ObjectLit)
		if !ok {
			continue
		}
		fieldPath, ok := objectKeyPathAtOffset(text, obj, offset)
		if !ok {
			continue
		}
		return goConfigFieldDefinition(path, cfg.Alias.Name, fieldPath, decls, projects)
	}
	for _, node := range allNodes(*body) {
		if spanContainsOffset(node.Selector.Alias.S, offset) {
			return goImportAliasDefinition(path, node.Selector.Alias.Name, decls, projects)
		}
		if spanContainsOffset(node.Selector.Export.S, offset) {
			return goNodeSelectorDefinition(path, node, decls, projects)
		}
		fieldPath, ok := objectKeyPathAtOffset(text, node.Body, offset)
		if !ok {
			continue
		}
		locations, found, err := goNodeFieldDefinition(path, node, fieldPath, decls, projects)
		if found || err != nil {
			return locations, found, err
		}
		if target, ok, err := compositeInputTarget(
			path, node, fieldPath, decls, projects,
		); ok || err != nil {
			if err != nil {
				return nil, true, err
			}
			return locationsForTargets(target), true, nil
		}
		return []protocol.Location{}, true, nil
	}
	return nil, false, nil
}

func libraryConfigTypeDefinition(
	path string,
	text string,
	offset int,
	inputs []syntax.InputDecl,
	decls definitionDecls,
	projects *ProjectCache,
) ([]protocol.Location, bool, error) {
	for _, input := range inputs {
		lib, ok := typeLibraryConfigAtOffset(text, input.Type, offset)
		if !ok || lib.Path == nil {
			continue
		}
		return goConfigTypeDefinitionForPath(path, lib.Path.Value, decls, projects)
	}
	return nil, false, nil
}

func typeLibraryConfigAtOffset(
	text string,
	typ parse.TypeExpr,
	offset int,
) (*parse.TypeLibraryConfig, bool) {
	switch v := typ.(type) {
	case *parse.TypeLibraryConfig:
		if typeLibraryConfigContainsOffset(text, v, offset) {
			return v, true
		}
	case *parse.TypeList:
		return typeLibraryConfigAtOffset(text, v.Elem, offset)
	case *parse.TypeMap:
		return typeLibraryConfigAtOffset(text, v.Elem, offset)
	case *parse.TypeOptional:
		return typeLibraryConfigAtOffset(text, v.Elem, offset)
	case *parse.TypeTuple:
		for _, elem := range v.Elements {
			if lib, ok := typeLibraryConfigAtOffset(text, elem, offset); ok {
				return lib, true
			}
		}
	case *parse.TypeObject:
		for _, field := range v.Fields {
			if field.Type == nil {
				continue
			}
			if lib, ok := typeLibraryConfigAtOffset(text, field.Type, offset); ok {
				return lib, true
			}
		}
	}
	return nil, false
}

func typeConstructorContainsOffset(
	text string,
	span parse.Span,
	name string,
	offset int,
) bool {
	start := span.Start.Offset
	end := start + len(name)
	if start < 0 || end > len(text) || text[start:end] != name {
		return spanContainsOffset(span, offset)
	}
	return offset >= start && offset < end
}

func typeLibraryConfigContainsOffset(
	text string,
	lib *parse.TypeLibraryConfig,
	offset int,
) bool {
	if lib == nil {
		return false
	}
	if typeConstructorContainsOffset(text, lib.S, "library-config", offset) {
		return true
	}
	return stringLiteralContainsOffset(text, lib.Path, offset)
}

func stringLiteralContainsOffset(text string, lit *parse.StringLit, offset int) bool {
	if lit == nil {
		return false
	}
	start := lit.S.Start.Offset
	if start < 0 || start >= len(text) || text[start] != '\'' {
		return spanContainsOffset(lit.S, offset)
	}
	end := singleQuotedLiteralEnd(text, start)
	return offset >= start && offset < end
}

func singleQuotedLiteralEnd(text string, start int) int {
	if strings.HasPrefix(text[start:], "'''") {
		if end := strings.Index(text[start+3:], "'''"); end >= 0 {
			return start + 3 + end + 3
		}
		return len(text)
	}
	for i := start + 1; i < len(text); i++ {
		if text[i] == '\\' {
			i++
			continue
		}
		if text[i] == '\'' {
			return i + 1
		}
	}
	return len(text)
}

func libraryConfigInputDefinition(
	path string,
	text string,
	offset int,
	inputs []syntax.InputDecl,
	decls definitionDecls,
	projects *ProjectCache,
) ([]protocol.Location, bool, error) {
	for _, input := range inputs {
		lib, ok := input.Type.(*parse.TypeLibraryConfig)
		if !ok || lib.Path == nil {
			continue
		}
		defaultObj := inputDefaultObject(input.Body)
		fieldPath, ok := objectKeyPathAtOffset(text, defaultObj, offset)
		if !ok {
			continue
		}
		return goConfigFieldDefinitionForPath(
			path, lib.Path.Value, fieldPath, decls, projects,
		)
	}
	return nil, false, nil
}

func definitionForToken(
	path string,
	text string,
	offset int,
	token string,
	decls definitionDecls,
	projects *ProjectCache,
) ([]protocol.Location, error) {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return []protocol.Location{}, nil
	}
	switch parts[0] {
	case "asset":
		if item, ok := decls.assets[parts[1]]; ok {
			return locationsForTargets(definitionTarget{
				path: path,
				text: text,
				span: item.Name.S,
			}), nil
		}
	case "input":
		if input, ok := decls.inputs[parts[1]]; ok {
			return locationsForTargets(definitionTarget{path: path, text: text, span: input.Name.S}), nil
		}
	case "local":
		if local, ok := decls.locals[parts[1]]; ok {
			return locationsForTargets(definitionTarget{path: path, text: text, span: local.Name.S}), nil
		}
	case string(syntax.NodeResource):
		return nodeReferenceDefinition(path, text, parts, syntax.NodeResource, decls, projects)
	case string(syntax.NodeDataSource):
		return nodeReferenceDefinition(path, text, parts, syntax.NodeDataSource, decls, projects)
	case string(syntax.NodeAction):
		return nodeReferenceDefinition(path, text, parts, syntax.NodeAction, decls, projects)
	default:
		if len(parts) == 2 {
			locations, err := selectorDefinition(path, offset, parts[0], parts[1], decls, projects)
			if err != nil || len(locations) > 0 {
				return locations, err
			}
			if locations, found, err := goFunctionDefinition(
				path, parts[0], parts[1], decls, projects,
			); found || err != nil {
				return locations, err
			}
		}
	}
	return []protocol.Location{}, nil
}

func nodeReferenceDefinition(
	path string,
	text string,
	parts []string,
	kind syntax.NodeKind,
	decls definitionDecls,
	projects *ProjectCache,
) ([]protocol.Location, error) {
	node, ok := decls.nodes[kind][parts[1]]
	if !ok {
		return []protocol.Location{}, nil
	}
	if len(parts) >= 3 {
		fieldPath := strings.Join(parts[2:], ".")
		if locations, found, err := goNodeRefFieldDefinition(
			path, node, fieldPath, decls, projects,
		); found || err != nil {
			return locations, err
		}
		if target, ok, err := compositeTarget(path, node, fieldPath, decls, projects); ok || err != nil {
			if err != nil {
				return nil, err
			}
			return locationsForTargets(target), nil
		}
		return []protocol.Location{}, nil
	}
	return locationsForTargets(definitionTarget{path: path, text: text, span: node.Name.S}), nil
}

func selectorDefinition(
	path string,
	offset int,
	alias string,
	export string,
	decls definitionDecls,
	projects *ProjectCache,
) ([]protocol.Location, error) {
	kinds := []syntax.NodeKind{
		syntax.NodeResource,
		syntax.NodeDataSource,
		syntax.NodeAction,
	}
	resolveNode := func(node syntax.NodeDecl) ([]protocol.Location, bool, error) {
		if locations, found, err := goNodeSelectorDefinition(
			path, node, decls, projects,
		); found || err != nil {
			return locations, found, err
		}
		target, ok, err := compositeTarget(path, node, "", decls, projects)
		if err != nil {
			return nil, false, err
		}
		if ok {
			return locationsForTargets(target), true, nil
		}
		return nil, false, nil
	}
	for _, kind := range kinds {
		byName := decls.nodes[kind]
		for _, name := range slices.Sorted(maps.Keys(byName)) {
			node := byName[name]
			if node.Selector.Alias.Name != alias || node.Selector.Export.Name != export {
				continue
			}
			if !spanContainsOffset(node.Selector.S, offset) &&
				!spanContainsOffset(node.Selector.Alias.S, offset) &&
				!spanContainsOffset(node.Selector.Export.S, offset) {
				continue
			}
			locations, found, err := resolveNode(node)
			if found || err != nil {
				return locations, err
			}
		}
	}
	for _, kind := range kinds {
		byName := decls.nodes[kind]
		for _, name := range slices.Sorted(maps.Keys(byName)) {
			node := byName[name]
			if node.Selector.Alias.Name != alias || node.Selector.Export.Name != export {
				continue
			}
			locations, found, err := resolveNode(node)
			if found || err != nil {
				return locations, err
			}
		}
	}
	return []protocol.Location{}, nil
}

func compositeTarget(
	path string,
	node syntax.NodeDecl,
	output string,
	decls definitionDecls,
	projects *ProjectCache,
) (definitionTarget, bool, error) {
	resolved, err := resolveImportAlias(path, node.Selector.Alias.Name, decls, projects)
	if err != nil || !resolved.found || !resolved.sourceOK {
		return definitionTarget{}, false, err
	}
	return findCompositeTarget(resolved.source, node.Kind, node.Selector.Export.Name, output, projects)
}

func compositeInputTarget(
	path string,
	node syntax.NodeDecl,
	fieldPath string,
	decls definitionDecls,
	projects *ProjectCache,
) (definitionTarget, bool, error) {
	inputName := fieldPath
	if inputName == "" {
		return definitionTarget{}, false, nil
	}
	resolved, err := resolveImportAlias(path, node.Selector.Alias.Name, decls, projects)
	if err != nil || !resolved.found || !resolved.sourceOK {
		return definitionTarget{}, false, err
	}
	return findCompositeInputTarget(
		resolved.source, node.Kind, node.Selector.Export.Name, inputName, projects,
	)
}

func findCompositeTarget(
	src *resolve.Source,
	kind syntax.NodeKind,
	export string,
	output string,
	projects *ProjectCache,
) (definitionTarget, bool, error) {
	if src == nil || src.Path == "" {
		return definitionTarget{}, false, nil
	}
	files, err := projects.compositeFiles(src.Path)
	if err != nil {
		return definitionTarget{}, false, err
	}
	for _, parsed := range files {
		for _, composite := range parsed.file.Library.Exports {
			if composite.Kind != kind || composite.Name.Name != export {
				continue
			}
			if output == "" {
				return definitionTarget{path: parsed.path, text: parsed.text, span: composite.Name.S}, true, nil
			}
			for _, out := range composite.Body.Outputs {
				if out.Name.Name == output {
					return definitionTarget{path: parsed.path, text: parsed.text, span: out.Name.S}, true, nil
				}
			}
		}
	}
	return definitionTarget{}, false, nil
}

func findCompositeInputTarget(
	src *resolve.Source,
	kind syntax.NodeKind,
	export string,
	input string,
	projects *ProjectCache,
) (definitionTarget, bool, error) {
	if src == nil || src.Path == "" {
		return definitionTarget{}, false, nil
	}
	files, err := projects.compositeFiles(src.Path)
	if err != nil {
		return definitionTarget{}, false, err
	}
	for _, parsed := range files {
		for _, composite := range parsed.file.Library.Exports {
			if composite.Kind != kind || composite.Name.Name != export {
				continue
			}
			for _, in := range composite.Body.Inputs {
				if in.Name.Name == input {
					return definitionTarget{path: parsed.path, text: parsed.text, span: in.Name.S}, true, nil
				}
			}
		}
	}
	return definitionTarget{}, false, nil
}

func goImportAliasDefinition(
	path string,
	alias string,
	decls definitionDecls,
	projects *ProjectCache,
) ([]protocol.Location, bool, error) {
	resolved, err := resolveImportAlias(path, alias, decls, projects)
	if err != nil || !resolved.found {
		return nil, false, err
	}
	index, found, err := goIndexForResolved(resolved)
	if err != nil || found {
		if err != nil {
			return nil, false, err
		}
		return goLocationDefinition(index.LibraryFunc)
	}
	if resolved.sourceOK {
		return singleCompositeExportDefinition(resolved.source, projects)
	}
	return []protocol.Location{}, false, nil
}

func singleCompositeExportDefinition(
	src *resolve.Source,
	projects *ProjectCache,
) ([]protocol.Location, bool, error) {
	if src == nil || src.Path == "" {
		return []protocol.Location{}, false, nil
	}
	files, err := projects.compositeFiles(src.Path)
	if err != nil {
		return nil, false, err
	}
	var target definitionTarget
	count := 0
	for _, parsed := range files {
		for _, composite := range parsed.file.Library.Exports {
			count++
			if count > 1 {
				return []protocol.Location{}, true, nil
			}
			target = definitionTarget{path: parsed.path, text: parsed.text, span: composite.Name.S}
		}
	}
	if count == 0 {
		return []protocol.Location{}, true, nil
	}
	return locationsForTargets(target), true, nil
}

func goNodeSelectorDefinition(
	path string,
	node syntax.NodeDecl,
	decls definitionDecls,
	projects *ProjectCache,
) ([]protocol.Location, bool, error) {
	resolved, err := resolveImportAlias(path, node.Selector.Alias.Name, decls, projects)
	if err != nil || !resolved.found {
		return nil, false, err
	}
	index, found, err := goIndexForResolved(resolved)
	if err != nil || !found {
		return []protocol.Location{}, found, err
	}
	loc, ok := index.Registrations[string(node.Kind)][node.Selector.Export.Name]
	if !ok {
		return []protocol.Location{}, true, nil
	}
	return goLocationDefinition(loc)
}

func goNodeFieldDefinition(
	path string,
	node syntax.NodeDecl,
	fieldPath string,
	decls definitionDecls,
	projects *ProjectCache,
) ([]protocol.Location, bool, error) {
	resolved, err := resolveImportAlias(path, node.Selector.Alias.Name, decls, projects)
	if err != nil || !resolved.found {
		return nil, false, err
	}
	index, found, err := goIndexForResolved(resolved)
	if err != nil || !found {
		return []protocol.Location{}, found, err
	}
	fields := index.InputFields[string(node.Kind)][node.Selector.Export.Name]
	loc, ok := fields[fieldPath]
	if !ok {
		return []protocol.Location{}, true, nil
	}
	return goLocationDefinition(loc)
}

func goNodeRefFieldDefinition(
	path string,
	node syntax.NodeDecl,
	fieldPath string,
	decls definitionDecls,
	projects *ProjectCache,
) ([]protocol.Location, bool, error) {
	resolved, err := resolveImportAlias(path, node.Selector.Alias.Name, decls, projects)
	if err != nil || !resolved.found {
		return nil, false, err
	}
	index, found, err := goIndexForResolved(resolved)
	if err != nil || !found {
		return []protocol.Location{}, found, err
	}
	fields := index.OutputFields[string(node.Kind)][node.Selector.Export.Name]
	if loc, ok := fields[fieldPath]; ok {
		return goLocationDefinition(loc)
	}
	fields = index.InputFields[string(node.Kind)][node.Selector.Export.Name]
	if loc, ok := fields[fieldPath]; ok {
		return goLocationDefinition(loc)
	}
	return []protocol.Location{}, true, nil
}

func goConfigTypeDefinitionForPath(
	path string,
	libraryPath string,
	decls definitionDecls,
	projects *ProjectCache,
) ([]protocol.Location, bool, error) {
	locations, found, err := goConfigTypeDefinitionForSchemaPath(path, libraryPath, projects)
	if err == nil && found {
		return locations, true, nil
	}
	for alias, imp := range decls.imports {
		if imp.Ref == nil || imp.Ref.Value != libraryPath {
			continue
		}
		return goConfigTypeDefinition(path, alias, decls, projects)
	}
	return []protocol.Location{}, true, nil
}

func goConfigTypeDefinitionForSchemaPath(
	path string,
	libraryPath string,
	projects *ProjectCache,
) ([]protocol.Location, bool, error) {
	index, found, err := goConfigIndexForSchemaPath(path, libraryPath, projects)
	if err != nil || !found {
		return []protocol.Location{}, found, err
	}
	return goLocationDefinition(index.ConfigType)
}

func goConfigTypeDefinition(
	path string,
	alias string,
	decls definitionDecls,
	projects *ProjectCache,
) ([]protocol.Location, bool, error) {
	resolved, err := resolveImportAlias(path, alias, decls, projects)
	if err != nil || !resolved.found {
		return nil, false, err
	}
	index, found, err := goIndexForResolved(resolved)
	if err != nil || !found {
		return []protocol.Location{}, found, err
	}
	return goLocationDefinition(index.ConfigType)
}

func goConfigFieldDefinitionForPath(
	path string,
	libraryPath string,
	fieldPath string,
	decls definitionDecls,
	projects *ProjectCache,
) ([]protocol.Location, bool, error) {
	locations, found, err := goConfigFieldDefinitionForSchemaPath(
		path, libraryPath, fieldPath, projects,
	)
	if err == nil && found {
		return locations, true, nil
	}
	for alias, imp := range decls.imports {
		if imp.Ref == nil || imp.Ref.Value != libraryPath {
			continue
		}
		return goConfigFieldDefinition(path, alias, fieldPath, decls, projects)
	}
	return []protocol.Location{}, true, nil
}

func goConfigFieldDefinitionForSchemaPath(
	path string,
	libraryPath string,
	fieldPath string,
	projects *ProjectCache,
) ([]protocol.Location, bool, error) {
	index, found, err := goConfigIndexForSchemaPath(path, libraryPath, projects)
	if err != nil || !found {
		return []protocol.Location{}, found, err
	}
	loc, ok := index.ConfigFields[fieldPath]
	if !ok {
		return []protocol.Location{}, true, nil
	}
	return goLocationDefinition(loc)
}

func goConfigFieldDefinition(
	path string,
	alias string,
	fieldPath string,
	decls definitionDecls,
	projects *ProjectCache,
) ([]protocol.Location, bool, error) {
	resolved, err := resolveImportAlias(path, alias, decls, projects)
	if err != nil || !resolved.found {
		return nil, false, err
	}
	index, found, err := goIndexForResolved(resolved)
	if err != nil || !found {
		return []protocol.Location{}, found, err
	}
	loc, ok := index.ConfigFields[fieldPath]
	if !ok {
		return []protocol.Location{}, true, nil
	}
	return goLocationDefinition(loc)
}

func goFunctionDefinition(
	path string,
	alias string,
	name string,
	decls definitionDecls,
	projects *ProjectCache,
) ([]protocol.Location, bool, error) {
	resolved, err := resolveImportAlias(path, alias, decls, projects)
	if err != nil || !resolved.found {
		return nil, false, err
	}
	index, found, err := goIndexForResolved(resolved)
	if err != nil || !found {
		return []protocol.Location{}, found, err
	}
	loc, ok := index.Functions[name]
	if !ok {
		return []protocol.Location{}, true, nil
	}
	return goLocationDefinition(loc)
}

func resolveImportAlias(
	path string,
	alias string,
	decls definitionDecls,
	projects *ProjectCache,
) (resolvedImport, error) {
	imp, ok := decls.imports[alias]
	if !ok || imp.Ref == nil {
		return resolvedImport{}, nil
	}
	if decls.analysis != nil {
		_, _ = decls.analysis.checked(projects)
		if resolved, ok := decls.analysis.imports[alias]; ok {
			return resolved, nil
		}
	}
	ref, err := resolve.ParseImportRef(imp.Ref.Value)
	if err != nil {
		return resolvedImport{}, err
	}
	project, err := projects.ProjectForPath(path)
	if err != nil {
		return resolvedImport{}, err
	}
	parent := &resolve.Source{Path: filepath.Dir(path)}
	src, ok, err := project.Resolver.ResolveNoFetchFrom(ref, parent)
	if err != nil {
		return resolvedImport{}, err
	}
	return resolvedImport{project: project, source: src, found: true, sourceOK: ok}, nil
}

func resolveLibraryConfigPath(
	path string,
	libraryPath string,
	projects *ProjectCache,
) (resolvedImport, error) {
	if projects == nil {
		return resolvedImport{}, nil
	}
	ref, err := resolve.ParseImportRef(libraryPath)
	if err != nil {
		return resolvedImport{}, nil
	}
	project, err := projects.ProjectForPath(path)
	if err != nil {
		return resolvedImport{}, err
	}
	parent := &resolve.Source{Path: filepath.Dir(path)}
	src, ok, err := project.Resolver.ResolveNoFetchFrom(ref, parent)
	if err != nil {
		return resolvedImport{}, err
	}
	return resolvedImport{project: project, source: src, found: true, sourceOK: ok}, nil
}

func goIndexForResolved(resolved resolvedImport) (*goschema.SourceIndex, bool, error) {
	if !resolved.sourceOK {
		return &goschema.SourceIndex{}, true, nil
	}
	if resolved.source == nil || resolved.source.Path == "" || !resolve.IsGoLibrary(resolved.source) {
		return nil, false, nil
	}
	resolved.project.EnsureGoModuleRoot(resolved.source)
	_, index, _, err := resolved.project.GoIndex.Read(resolved.source.Path)
	if err != nil {
		return nil, true, err
	}
	return index, true, nil
}

func goConfigIndexForSchemaPath(
	path string,
	libraryPath string,
	projects *ProjectCache,
) (*goschema.SourceIndex, bool, error) {
	resolved, err := resolveLibraryConfigPath(path, libraryPath, projects)
	if err != nil || !resolved.found {
		return nil, false, err
	}
	if !resolved.sourceOK {
		return &goschema.SourceIndex{}, true, nil
	}
	if resolved.source == nil || resolved.source.Path == "" || !resolve.IsGoLibrary(resolved.source) {
		return nil, false, nil
	}
	resolved.project.EnsureGoModuleRoot(resolved.source)
	_, index, _, err := resolved.project.GoIndex.ReadLibraryConfiguration(resolved.source.Path)
	if err != nil {
		return nil, false, nil
	}
	return index, true, nil
}

func goLocationDefinition(
	loc goschema.GoLocation,
) ([]protocol.Location, bool, error) {
	if loc.Path == "" {
		return []protocol.Location{}, true, nil
	}
	text, err := os.ReadFile(loc.Path)
	if err != nil {
		return nil, true, err
	}
	source := string(text)
	lines := buildLineInfo(source)
	end := goLocationEnd(source, loc.Offset)
	return []protocol.Location{{
		URI: PathToFileURI(loc.Path),
		Range: protocol.Range{
			Start: offsetToLSPWithLines(source, lines, loc.Offset),
			End:   offsetToLSPWithLines(source, lines, end),
		},
	}}, true, nil
}

func goLocationEnd(text string, start int) int {
	if start < 0 || start >= len(text) {
		return start
	}
	if text[start] == '"' {
		for i := start + 1; i < len(text); i++ {
			if text[i] == '\\' {
				i++
				continue
			}
			if text[i] == '"' {
				return i + 1
			}
		}
		return start
	}
	return symbolEnd(text, start)
}

func locationsForTargets(targets ...definitionTarget) []protocol.Location {
	locations := make([]protocol.Location, 0, len(targets))
	for _, target := range targets {
		locations = append(locations, protocol.Location{
			URI:   PathToFileURI(target.path),
			Range: rangeFromSpan(target.text, target.span),
		})
	}
	return locations
}

func allNodes(body syntax.FactoryBody) []syntax.NodeDecl {
	count := len(body.Resources) + len(body.Data) + len(body.Actions)
	nodes := make([]syntax.NodeDecl, 0, count)
	nodes = append(nodes, body.Resources...)
	nodes = append(nodes, body.Data...)
	nodes = append(nodes, body.Actions...)
	return nodes
}

func inputDefaultObject(body *parse.ObjectLit) *parse.ObjectLit {
	if body == nil {
		return nil
	}
	for _, field := range body.Fields {
		name, ok := fieldKeyName(field.Key)
		if !ok || name != "default" {
			continue
		}
		obj, ok := field.Value.(*parse.ObjectLit)
		if ok {
			return obj
		}
	}
	return nil
}

func objectKeyPathAtOffset(text string, obj *parse.ObjectLit, offset int) (string, bool) {
	return objectKeyPathAtOffsetPrefix(text, obj, offset, "")
}

func objectKeyPathAtOffsetPrefix(
	text string,
	obj *parse.ObjectLit,
	offset int,
	prefix string,
) (string, bool) {
	if obj == nil {
		return "", false
	}
	for _, field := range obj.Fields {
		name, ok := fieldKeyName(field.Key)
		if !ok {
			continue
		}
		path := prefix + name
		if fieldKeyContainsOffset(text, field.Key, offset) {
			return path, true
		}
		if child, ok := field.Value.(*parse.ObjectLit); ok {
			if found, ok := objectKeyPathAtOffsetPrefix(text, child, offset, path+"."); ok {
				return found, true
			}
		}
		if field.Decl != nil {
			if found, ok := objectKeyPathAtOffsetPrefix(
				text, field.Decl.Body, offset, path+".",
			); ok {
				return found, true
			}
		}
	}
	return "", false
}

func fieldKeyName(key parse.FieldKey) (string, bool) {
	switch key.Kind {
	case parse.FieldIdent:
		return key.Name, true
	case parse.FieldString:
		return key.String, true
	case parse.FieldPath:
		return strings.Join(key.Path, "."), true
	default:
		return "", false
	}
}

func identContainsOffset(text string, ident syntax.Ident, offset int) bool {
	start := ident.S.Start.Offset
	if start < 0 || start >= len(text) {
		return spanContainsOffset(ident.S, offset)
	}
	return offset >= start && offset < symbolEnd(text, start)
}

func fieldKeyContainsOffset(text string, key parse.FieldKey, offset int) bool {
	switch key.Kind {
	case parse.FieldIdent, parse.FieldPath:
		start := key.S.Start.Offset
		if start < 0 || start >= len(text) {
			return spanContainsOffset(key.S, offset)
		}
		return offset >= start && offset < symbolEnd(text, start)
	case parse.FieldString:
		return spanContainsOffset(key.S, offset)
	default:
		return false
	}
}

func spanContainsOffset(span parse.Span, offset int) bool {
	start := span.Start.Offset
	end := span.End.Offset
	if end <= start {
		return offset == start
	}
	return offset >= start && offset < end
}

func tokenAtOffset(text string, offset int) definitionToken {
	if offset < 0 || offset > len(text) {
		return definitionToken{}
	}
	if offset == len(text) && offset > 0 {
		offset--
	}
	if offsetInCommentOrString(text, offset) {
		return definitionToken{}
	}
	start := offset
	for start > 0 && isSymbolByte(text[start-1]) {
		start--
	}
	end := offset
	for end < len(text) && isSymbolByte(text[end]) {
		end++
	}
	if start == end {
		return definitionToken{}
	}
	return definitionToken{text: text[start:end], start: start, end: end}
}

// offsetInCommentOrString reports whether offset falls inside a `#`
// comment or string literal text (excluding `{{ ... }}` interpolation
// slots, where identifier lookups remain valid).
func offsetInCommentOrString(text string, offset int) bool {
	for i := 0; i < len(text) && i <= offset; {
		switch {
		case text[i] == '#':
			end := i + 1
			for end < len(text) && text[end] != '\n' {
				end++
			}
			if offset <= end {
				return true
			}
			i = end + 1
		case strings.HasPrefix(text[i:], "$'''"):
			inText, next := scanTripleStringForOffset(text, i+4, offset, true)
			if next < 0 {
				return inText
			}
			i = next
		case strings.HasPrefix(text[i:], "'''"):
			inText, next := scanTripleStringForOffset(text, i+3, offset, false)
			if next < 0 {
				return inText
			}
			i = next
		case strings.HasPrefix(text[i:], "$'"):
			inText, next := scanSingleStringForOffset(text, i+2, offset, true)
			if next < 0 {
				return inText
			}
			i = next
		case text[i] == '\'':
			inText, next := scanSingleStringForOffset(text, i+1, offset, false)
			if next < 0 {
				return inText
			}
			i = next
		default:
			i++
		}
	}
	return false
}

func scanSingleStringForOffset(text string, i, offset int, interp bool) (bool, int) {
	for i < len(text) {
		if i > offset {
			return true, -1
		}
		if text[i] == '\\' {
			if interp && i+2 < len(text) && text[i+1] == '{' && text[i+2] == '{' {
				i += 3
				continue
			}
			i += 2
			continue
		}
		if interp && i+1 < len(text) && text[i] == '{' && text[i+1] == '{' {
			closePos := findInterpolationSlotEnd(text, i+2)
			if closePos < 0 {
				if offset < i+2 {
					return true, -1
				}
				return offsetInCommentOrString(text[i+2:], offset-(i+2)), -1
			}
			if offset < closePos {
				if offset < i+2 {
					return true, -1
				}
				return offsetInCommentOrString(text[i+2:closePos], offset-(i+2)), -1
			}
			i = closePos + 2
			continue
		}
		if text[i] == '\'' {
			if offset <= i {
				return true, -1
			}
			return false, i + 1
		}
		if text[i] == '\n' {
			if offset <= i {
				return true, -1
			}
			return false, i + 1
		}
		i++
	}
	return true, -1
}

func scanTripleStringForOffset(text string, i, offset int, interp bool) (bool, int) {
	for i < len(text) {
		if i > offset {
			return true, -1
		}
		if interp && text[i] == '\\' && i+2 < len(text) &&
			text[i+1] == '{' && text[i+2] == '{' {
			i += 3
			continue
		}
		if interp && i+1 < len(text) && text[i] == '{' && text[i+1] == '{' {
			closePos := findInterpolationSlotEnd(text, i+2)
			if closePos < 0 {
				if offset < i+2 {
					return true, -1
				}
				return offsetInCommentOrString(text[i+2:], offset-(i+2)), -1
			}
			if offset < closePos {
				if offset < i+2 {
					return true, -1
				}
				return offsetInCommentOrString(text[i+2:closePos], offset-(i+2)), -1
			}
			i = closePos + 2
			continue
		}
		if strings.HasPrefix(text[i:], "'''") {
			if offset < i+3 {
				return true, -1
			}
			return false, i + 3
		}
		i++
	}
	return true, -1
}

func findInterpolationSlotEnd(text string, start int) int {
	braceDepth := 0
	for i := start; i < len(text); {
		switch {
		case text[i] == '#':
			for i < len(text) && text[i] != '\n' {
				i++
			}
		case strings.HasPrefix(text[i:], "'''"):
			end := strings.Index(text[i+3:], "'''")
			if end < 0 {
				return -1
			}
			i = i + 3 + end + 3
		case text[i] == '\'':
			i++
			for i < len(text) {
				if text[i] == '\\' {
					i += 2
					continue
				}
				if text[i] == '\'' || text[i] == '\n' {
					i++
					break
				}
				i++
			}
		case text[i] == '{':
			braceDepth++
			i++
		case text[i] == '}':
			if braceDepth == 0 && i+1 < len(text) && text[i+1] == '}' {
				return i
			}
			if braceDepth > 0 {
				braceDepth--
			}
			i++
		default:
			i++
		}
	}
	return -1
}
