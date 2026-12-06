package lsp

import (
	"fmt"
	"strings"

	"github.com/cloudboss/unobin/pkg/check"
	"github.com/cloudboss/unobin/pkg/lang/parse"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
	"github.com/cloudboss/unobin/pkg/lsp/protocol"
	"github.com/cloudboss/unobin/pkg/typecheck"
)

// HoverForText resolves a hover request.
func HoverForText(
	path string,
	text string,
	pos protocol.Position,
	projects *ProjectCache,
) (*protocol.Hover, *protocol.ResponseError) {
	return hoverForText(path, text, pos, projects, nil)
}

func hoverForText(
	path string,
	text string,
	pos protocol.Position,
	projects *ProjectCache,
	analysis *documentAnalysis,
) (*protocol.Hover, *protocol.ResponseError) {
	offset, ok := lspToOffsetWithLines(text, analysis.lineInfo(text), pos)
	if !ok {
		return nil, protocol.InvalidParams("invalid document position")
	}
	file, err := analysis.syntaxFile(path, text)
	if err != nil {
		return nil, nil
	}
	if projects == nil {
		projects = NewProjectCache("")
	}
	body, hasScope := definitionBodyForOffset(file, offset)
	decls := analysis.declarationsFor(body)
	if hasScope {
		hover, found, err := hoverAtOffset(
			path, text, offset, body, decls, projects,
		)
		if found || err != nil {
			if err != nil {
				return nil, protocol.InternalError(err)
			}
			return hover, nil
		}
	}
	tok := tokenAtOffset(text, offset)
	if tok.text == "" {
		return nil, nil
	}
	hover, err := hoverForToken(path, tok.text, body, decls, projects)
	if err != nil {
		return nil, protocol.InternalError(err)
	}
	return hover, nil
}

func hoverAtOffset(
	path string,
	text string,
	offset int,
	body *syntax.FactoryBody,
	decls definitionDecls,
	projects *ProjectCache,
) (*protocol.Hover, bool, error) {
	if body == nil {
		return nil, false, nil
	}
	if reference := assetPathAtOffset(text, body, offset); reference != nil {
		return assetHover(path, body, reference, projects), true, nil
	}
	if hover, found, err := libraryConfigInputHover(
		path, text, offset, body.Inputs, decls, projects,
	); found || err != nil {
		return hover, found, err
	}
	for _, cfg := range body.LibraryConfigs {
		obj, ok := cfg.Value.(*parse.ObjectLit)
		if !ok {
			continue
		}
		fieldPath, ok := objectKeyPathAtOffset(text, obj, offset)
		if !ok {
			continue
		}
		return goConfigFieldHover(path, cfg.Alias.Name, fieldPath, decls, projects)
	}
	for _, node := range allNodes(*body) {
		fieldPath, ok := objectKeyPathAtOffset(text, node.Body, offset)
		if !ok {
			continue
		}
		return goNodeFieldHover(path, node, fieldPath, decls, projects)
	}
	return nil, false, nil
}

func libraryConfigInputHover(
	path string,
	text string,
	offset int,
	inputs []syntax.InputDecl,
	decls definitionDecls,
	projects *ProjectCache,
) (*protocol.Hover, bool, error) {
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
		return goConfigFieldHoverForPath(path, lib.Path.Value, fieldPath, decls, projects)
	}
	return nil, false, nil
}

func hoverForToken(
	path string,
	token string,
	body *syntax.FactoryBody,
	decls definitionDecls,
	projects *ProjectCache,
) (*protocol.Hover, error) {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return nil, nil
	}
	switch parts[0] {
	case "asset":
		if _, ok := decls.assets[parts[1]]; ok {
			return assetHoverFromToken(path, token, body, projects), nil
		}
	case "input":
		if input, ok := decls.inputs[parts[1]]; ok {
			return plainHover(inputHoverText(input)), nil
		}
	case "local":
		if local, ok := decls.locals[parts[1]]; ok {
			if decls.analysis != nil {
				checked, _ := decls.analysis.checked(projects)
				if checked != nil {
					if typ, ok := checked.LocalTypes[local.Name.Name]; ok {
						return plainHover(fmt.Sprintf("local %s: %s",
							local.Name.Name, typ.String())), nil
					}
					return plainHover("local " + local.Name.Name), nil
				}
			}
			text, err := localHoverText(path, body, local, projects)
			if err != nil {
				return nil, err
			}
			return plainHover(text), nil
		}
	case string(syntax.NodeResource):
		return hoverForNodeRef(path, parts, syntax.NodeResource, decls, projects)
	case string(syntax.NodeDataSource):
		return hoverForNodeRef(path, parts, syntax.NodeDataSource, decls, projects)
	case string(syntax.NodeAction):
		return hoverForNodeRef(path, parts, syntax.NodeAction, decls, projects)
	default:
		if len(parts) == 2 {
			if hover, found, err := goFunctionHover(
				path, parts[0], parts[1], decls, projects,
			); found || err != nil {
				return hover, err
			}
		}
	}
	return nil, nil
}

func assetHoverFromToken(
	path string,
	token string,
	body *syntax.FactoryBody,
	projects *ProjectCache,
) *protocol.Hover {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return nil
	}
	set := editorAssetSet(path, body, projects)
	item, ok := set.Asset(parts[1])
	if !ok {
		return nil
	}
	entry, ok := item.Entry("")
	if !ok {
		return nil
	}
	return plainHover(fmt.Sprintf(
		"asset.%s\nkind: %s\nmode: %s\ncontent-sha256: %s",
		parts[1],
		entry.Kind,
		entry.Mode,
		entry.ContentSHA256,
	))
}

func hoverForNodeRef(
	path string,
	parts []string,
	kind syntax.NodeKind,
	decls definitionDecls,
	projects *ProjectCache,
) (*protocol.Hover, error) {
	node, ok := decls.nodes[kind][parts[1]]
	if !ok {
		return nil, nil
	}
	if len(parts) >= 3 {
		fieldPath := strings.Join(parts[2:], ".")
		if hover, found, err := goNodeRefFieldHover(
			path, node, fieldPath, decls, projects,
		); found || err != nil {
			return hover, err
		}
		return nil, nil
	}
	return plainHover(fmt.Sprintf("%s %s: %s.%s",
		node.Kind, node.Name.Name, node.Selector.Alias.Name, node.Selector.Export.Name)), nil
}

func localHoverText(
	path string,
	body *syntax.FactoryBody,
	local syntax.LocalDecl,
	projects *ProjectCache,
) (string, error) {
	fallback := "local " + local.Name.Name
	if body == nil || local.Value == nil {
		return fallback, nil
	}
	libs, err := diagnosticLibraries(path, *body, projects)
	if err != nil {
		return "", err
	}
	var inferred *typecheck.Type
	_ = check.NewSyntax(*body, libs, nil, "").References(func(
		expr parse.Expr,
		typ typecheck.Type,
	) {
		if expr == local.Value {
			inferred = &typ
		}
	})
	if inferred == nil {
		return fallback, nil
	}
	return fmt.Sprintf("local %s: %s", local.Name.Name, inferred.String()), nil
}

func inputHoverText(input syntax.InputDecl) string {
	parts := []string{fmt.Sprintf("input %s: %s", input.Name.Name, typeExprString(input.Type))}
	if description := inputDescription(input.Body); description != "" {
		parts = append(parts, description)
	}
	return strings.Join(parts, "\n")
}

func inputDescription(body *parse.ObjectLit) string {
	if body == nil {
		return ""
	}
	for _, field := range body.Fields {
		name, ok := fieldKeyName(field.Key)
		if !ok || name != "description" {
			continue
		}
		lit, ok := field.Value.(*parse.StringLit)
		if ok {
			return lit.Value
		}
	}
	return ""
}

func typeExprString(t parse.TypeExpr) string {
	if lib, ok := t.(*parse.TypeLibraryConfig); ok && lib.Path != nil {
		return "library-config('" + strings.ReplaceAll(lib.Path.Value, "'", `\'`) + "')"
	}
	return typecheck.FromLang(t).String()
}

func goNodeFieldHover(
	path string,
	node syntax.NodeDecl,
	fieldPath string,
	decls definitionDecls,
	projects *ProjectCache,
) (*protocol.Hover, bool, error) {
	typeSchema, found, err := goNodeSchema(path, node, decls, projects)
	if err != nil || !found || typeSchema == nil {
		return nil, found, err
	}
	typ, ok := typeForFieldPath(typeSchema.Inputs, fieldPath)
	if !ok {
		return nil, true, nil
	}
	return plainHover(fieldHoverText(fieldPath, typ)), true, nil
}

func goNodeRefFieldHover(
	path string,
	node syntax.NodeDecl,
	fieldPath string,
	decls definitionDecls,
	projects *ProjectCache,
) (*protocol.Hover, bool, error) {
	typeSchema, found, err := goNodeSchema(path, node, decls, projects)
	if err != nil || !found || typeSchema == nil {
		return nil, found, err
	}
	if typ, ok := typeForFieldPath(typeSchema.Outputs, fieldPath); ok {
		return plainHover(fieldHoverText(fieldPath, typ)), true, nil
	}
	if typ, ok := typeForFieldPath(typeSchema.Inputs, fieldPath); ok {
		return plainHover(fieldHoverText(fieldPath, typ)), true, nil
	}
	return nil, true, nil
}

func goConfigFieldHoverForPath(
	path string,
	libraryPath string,
	fieldPath string,
	decls definitionDecls,
	projects *ProjectCache,
) (*protocol.Hover, bool, error) {
	for alias, imp := range decls.imports {
		if imp.Ref == nil || imp.Ref.Value != libraryPath {
			continue
		}
		return goConfigFieldHover(path, alias, fieldPath, decls, projects)
	}
	return nil, true, nil
}

func goConfigFieldHover(
	path string,
	alias string,
	fieldPath string,
	decls definitionDecls,
	projects *ProjectCache,
) (*protocol.Hover, bool, error) {
	resolved, err := resolveImportAlias(path, alias, decls, projects)
	if err != nil || !resolved.found {
		return nil, false, err
	}
	schema, found, err := goSchemaForResolved(resolved)
	if err != nil || !found {
		return nil, found, err
	}
	typ, ok := typeForFieldPath(schema.Configuration, fieldPath)
	if !ok {
		return nil, true, nil
	}
	return plainHover(fieldHoverText(fieldPath, typ)), true, nil
}

func goFunctionHover(
	path string,
	alias string,
	name string,
	decls definitionDecls,
	projects *ProjectCache,
) (*protocol.Hover, bool, error) {
	resolved, err := resolveImportAlias(path, alias, decls, projects)
	if err != nil || !resolved.found {
		return nil, false, err
	}
	schema, found, err := goSchemaForResolved(resolved)
	if err != nil || !found {
		return nil, found, err
	}
	sig, ok := schema.Functions[name]
	if !ok {
		return nil, true, nil
	}
	return plainHover(functionSignature(name, sig)), true, nil
}

func fieldHoverText(fieldPath string, typ typecheck.Type) string {
	return fmt.Sprintf("%s: %s", lastFieldName(fieldPath), typ.String())
}

func lastFieldName(fieldPath string) string {
	idx := strings.LastIndex(fieldPath, ".")
	if idx < 0 {
		return fieldPath
	}
	return fieldPath[idx+1:]
}

func functionSignature(name string, sig typecheck.FuncSig) string {
	params := make([]string, 0, len(sig.Params)+1)
	for _, param := range sig.Params {
		params = append(params, param.String())
	}
	if sig.Variadic != nil {
		params = append(params, "..."+sig.Variadic.String())
	}
	return fmt.Sprintf("%s(%s) %s", name, strings.Join(params, ", "), sig.Result.String())
}

func plainHover(value string) *protocol.Hover {
	return &protocol.Hover{
		Contents: protocol.MarkupContent{Kind: protocol.MarkupKindPlainText, Value: value},
	}
}
