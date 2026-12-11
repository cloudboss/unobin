package check

import (
	"maps"
	"slices"
	"strings"

	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
	"github.com/cloudboss/unobin/pkg/runtime"
	"github.com/cloudboss/unobin/pkg/typecheck"
)

// checkTypes runs the type-compatibility pass over every body in
// the DAG once the reference checker has resolved identifiers. It
// walks each node's body, looks up the field's declared type from
// the resolved library's schema, and asks typecheck.Check to
// validate the expression against it. Composite output and
// constraint predicate bodies are walked too. Anything the schema
// cannot describe (composite outputs, unknown Go field types) comes
// back as typecheck.TUnknown and the inferrer skips silently.
func (c *referenceChecker) checkTypes() {
	for _, addr := range slices.Sorted(maps.Keys(c.dag.Nodes)) {
		n := c.dag.Nodes[addr]
		switch n.Kind {
		case runtime.NodeResource, runtime.NodeDataSource, runtime.NodeAction:
		default:
			continue
		}
		targets := c.bodyTargets(n)
		scope := c.scopeFor(n)
		c.checkBodyTypes(n.Body, targets, scope, n)
		c.checkRequiredPresence(n, targets)
	}
	c.checkLibraryConfigDecls()
	c.checkRequiredLibraryConfigBindings()
	c.checkLocalsBodyTypes()
	c.checkOutputBodyTypes()
	c.checkConstraintTypes()
}

func (c *referenceChecker) checkLibraryConfigDecls() {
	for _, scope := range c.bodyScopesInOrder() {
		if scope.body == nil {
			continue
		}
		c.checkLibraryConfigDeclsForScope(scope.address, *scope.body)
	}
}

func (c *referenceChecker) checkRequiredLibraryConfigBindings() {
	for _, missing := range runtime.MissingLibraryConfigs(c.dag, c.libraries[""]) {
		n := c.dag.Nodes[missing.Address]
		if n == nil || n.Body == nil {
			continue
		}
		c.addf(n.Body.Span().Start,
			"library %q requires library-configs.%s", missing.Alias, missing.Alias)
	}
}

func (c *referenceChecker) checkLibraryConfigDeclsForScope(
	scope string,
	body syntax.FactoryBody,
) {
	if len(body.LibraryConfigs) == 0 {
		return
	}
	s := c.scopeForLibraryConfig(scope)
	for _, decl := range body.LibraryConfigs {
		target, ok := c.libraryConfigTypeForAlias(scope, decl.Alias.Name, decl.Alias.S.Start)
		if !ok {
			continue
		}
		typecheck.Check(decl.Value, target, s, c.errs)
	}
}

func (c *referenceChecker) scopeForLibraryConfig(scope string) *typecheck.Scope {
	s := &typecheck.Scope{
		Inputs:         c.scopeInputs(scope),
		LookupNode:     c.lookupNodeFor(scope),
		LookupAsset:    c.lookupAssetFor(scope),
		LookupFunction: c.lookupFunctionFor(scope),
		Observe:        c.observe,
	}
	s.LookupLocal = c.lookupLocalFor(scope, s)
	return s
}

func (c *referenceChecker) libraryConfigTypeForAlias(
	scope string,
	alias string,
	pos lang.Position,
) (typecheck.Type, bool) {
	libs := c.libraries[scope]
	if libs == nil {
		c.addf(pos, "library-configs.%s has no resolved imports", alias)
		return typecheck.TUnknown(), false
	}
	lib := libs[alias]
	if lib == nil {
		c.addf(pos, "library-configs.%s names an unknown import alias", alias)
		return typecheck.TUnknown(), false
	}
	path, ok := c.importPathForAlias(scope, alias)
	if !ok {
		path = alias
	}
	target, ok := libraryConfigType(path, lib)
	if !ok {
		c.addf(pos, "library-configs.%s declares config for a library without config", alias)
		return typecheck.TUnknown(), false
	}
	return target, true
}

func (c *referenceChecker) importPathForAlias(scope string, alias string) (string, bool) {
	for _, imp := range c.importsForScope(scope) {
		if imp.Alias.Name == alias && imp.Ref != nil {
			return imp.Ref.Value, true
		}
	}
	return "", false
}

// checkLocalsBodyTypes infers every local's expression with the real
// error list. Lazy lookups elsewhere infer a local with a discarded
// list, so a mistake inside a local is reported here, once, at its
// declaration.
func (c *referenceChecker) checkLocalsBodyTypes() {
	for _, scope := range c.bodyScopesInOrder() {
		c.checkLocalsBlockTypes(scope.address)
	}
}

func (c *referenceChecker) checkLocalsBlockTypes(scope string) {
	exprs := c.localExprsFor(scope)
	if len(exprs) == 0 {
		return
	}
	s := &typecheck.Scope{
		Inputs:         c.scopeInputs(scope),
		LookupNode:     c.lookupNodeFor(scope),
		LookupAsset:    c.lookupAssetFor(scope),
		LookupFunction: c.lookupFunctionFor(scope),
		Observe:        c.observe,
	}
	s.LookupLocal = c.lookupLocalFor(scope, s)
	names := make([]string, 0, len(exprs))
	for name := range exprs {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		typecheck.Infer(exprs[name], typecheck.TUnknown(), s, c.errs)
	}
}

// checkRequiredPresence reports body fields a node's schema requires
// but the body leaves out. A field is required when its declared type
// is not optional and no default is declared for it; an Unknown type
// stays unchecked, since it may stand for a type the schema cannot
// describe. Nodes whose schema cannot be located check nothing, so a
// missing-schema library does not block compile.
func (c *referenceChecker) checkRequiredPresence(
	n *runtime.Node, targets map[string]typecheck.Type,
) {
	if len(targets) == 0 {
		return
	}
	obj, ok := n.Body.(*lang.ObjectLit)
	if !ok {
		return
	}
	present := make(map[string]bool, len(obj.Fields))
	for _, fld := range obj.Fields {
		key, ok := bodyFieldKey(fld.Key)
		if !ok {
			continue
		}
		present[key] = true
	}
	defaulted := c.defaultedInputs(n)
	names := make([]string, 0, len(targets))
	for name := range targets {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		t := targets[name]
		if t.Kind == typecheck.Optional || t.Kind == typecheck.Unknown {
			continue
		}
		if present[name] || defaulted[name] {
			continue
		}
		c.addf(n.Body.Span().Start,
			"missing required input %q on %s.%s", name, n.Alias, n.Type)
	}
}

// defaultedInputs returns the top-level input names the node's type
// declares a default for. A nested default does not excuse its
// top-level parent.
func (c *referenceChecker) defaultedInputs(n *runtime.Node) map[string]bool {
	if n.IsComposite() {
		if n.CompositeSyntaxBody == nil {
			return nil
		}
		out := map[string]bool{}
		for _, decl := range n.CompositeSyntaxBody.Inputs {
			if _, _, defaulted := syntaxInputType(decl); defaulted {
				out[decl.Name.Name] = true
			}
		}
		return out
	}
	ts := c.lookupTypeSchema(n)
	if ts == nil {
		return nil
	}
	out := make(map[string]bool, len(ts.Defaults))
	for _, d := range ts.Defaults {
		rest, ok := strings.CutPrefix(d.Field, "input.")
		if !ok {
			continue
		}
		if !strings.Contains(rest, ".") {
			out[rest] = true
		}
	}
	return out
}

// bodyTargets returns the per-field type targets for a node body.
// Returns nil when the node's schema cannot be located; the caller
// then runs the body's expressions with no target (free inference)
// so missing-schema libraries do not block compile.
func (c *referenceChecker) bodyTargets(n *runtime.Node) map[string]typecheck.Type {
	if n.IsComposite() {
		return c.compositeInputTargets(n)
	}
	return c.goInputTargets(n)
}

func (c *referenceChecker) compositeInputTargets(n *runtime.Node) map[string]typecheck.Type {
	if n.CompositeSyntaxBody == nil {
		return nil
	}
	return inputTargets(c.syntaxInputFields(n.Address, n.CompositeSyntaxBody.Inputs))
}

func inputTargets(fields []typecheck.ObjectField) map[string]typecheck.Type {
	out := make(map[string]typecheck.Type, len(fields))
	for _, f := range fields {
		t := f.Type
		if f.Optional {
			t = typecheck.TOptional(t)
		}
		out[f.Name] = t
	}
	return out
}

func (c *referenceChecker) syntaxInputFields(
	scope string,
	decls []syntax.InputDecl,
) []typecheck.ObjectField {
	fields := make([]typecheck.ObjectField, 0, len(decls))
	for _, decl := range decls {
		inner, optional, defaulted := syntaxInputType(decl)
		fields = append(fields, typecheck.ObjectField{
			Name:      decl.Name.Name,
			Type:      c.typeFromLangInput(scope, inner),
			Optional:  optional,
			Defaulted: defaulted,
		})
	}
	return fields
}

func syntaxInputType(decl syntax.InputDecl) (lang.TypeExpr, bool, bool) {
	if opt, ok := decl.Type.(*lang.TypeOptional); ok {
		return opt.Elem, true, false
	}
	if inputDeclHasDefault(decl.Body) {
		return decl.Type, false, true
	}
	return decl.Type, false, false
}

func (c *referenceChecker) typeFromLangInput(scope string, t lang.TypeExpr) typecheck.Type {
	return typecheck.FromLangWith(t, func(lib *lang.TypeLibraryConfig) typecheck.Type {
		return c.libraryConfigInputType(scope, lib)
	})
}

func (c *referenceChecker) libraryConfigInputType(
	scope string,
	t *lang.TypeLibraryConfig,
) typecheck.Type {
	if t == nil || t.Path == nil {
		return typecheck.TUnknown()
	}
	path := t.Path.Value
	if schemas, ok := c.libraryConfigSchemas[scope]; ok {
		schema, found := schemas[path]
		if !found {
			c.addf(t.Path.S.Start,
				"library-config %q has no resolved schema dependency", path)
			return typecheck.TUnknown()
		}
		if schema.Path == "" {
			return typecheck.TUnknown()
		}
		return schema.TypecheckType()
	}
	libs := c.libraries[scope]
	if libs == nil {
		c.addf(t.Path.S.Start, "library-config %q has no resolved imports", path)
		return typecheck.TUnknown()
	}
	imports := c.importsForScope(scope)
	var out typecheck.Type
	matched := false
	for _, imp := range imports {
		if imp.Ref == nil || imp.Ref.Value != path {
			continue
		}
		matched = true
		lib := libs[imp.Alias.Name]
		if lib == nil {
			c.addf(t.Path.S.Start, "library-config %q: alias %q is unresolved",
				path, imp.Alias.Name)
			continue
		}
		got, ok := libraryConfigType(path, lib)
		if !ok {
			c.addf(t.Path.S.Start, "library-config %q: alias %q declares no config",
				path, imp.Alias.Name)
			continue
		}
		if !out.IsKnown() && out.Kind == typecheck.Unknown {
			out = got
			continue
		}
		if !out.Equal(got) {
			c.addf(t.Path.S.Start,
				"library-config %q: aliases disagree on config schema", path)
			return typecheck.TUnknown()
		}
	}
	if !matched {
		c.addf(t.Path.S.Start, "library-config path %q is not imported in this body", path)
		return typecheck.TUnknown()
	}
	if out.Kind == typecheck.Unknown {
		return typecheck.TUnknown()
	}
	return out
}

func (c *referenceChecker) importsForScope(scope string) []syntax.ImportDecl {
	if scope == "" {
		if c.rootSyntax == nil {
			return nil
		}
		return c.rootSyntax.Imports
	}
	node, ok := c.dag.Nodes[scope]
	if !ok || node.CompositeSyntaxBody == nil {
		return nil
	}
	return node.CompositeSyntaxBody.Imports
}

func libraryConfigType(path string, lib *runtime.Library) (typecheck.Type, bool) {
	if lib == nil {
		return typecheck.TUnknown(), false
	}
	schema, ok, err := runtime.LibraryConfigSchemaFromLibrary(path, lib)
	if err != nil {
		return typecheck.TUnknown(), false
	}
	if ok {
		return schema.TypecheckType(), true
	}
	if lib.Schema != nil && lib.Schema.HasConfiguration {
		return typecheck.TUnknown(), true
	}
	if !libraryKnown(lib) {
		return typecheck.TUnknown(), true
	}
	return typecheck.TUnknown(), false
}

func inputDeclHasDefault(decl *lang.ObjectLit) bool {
	if decl == nil {
		return false
	}
	for _, fld := range decl.Fields {
		if fld.Key.Kind == lang.FieldIdent && fld.Key.Name == "default" {
			return true
		}
	}
	return false
}

func (c *referenceChecker) goInputTargets(n *runtime.Node) map[string]typecheck.Type {
	ts := c.lookupTypeSchema(n)
	if ts == nil || ts.Inputs == nil {
		return nil
	}
	return ts.Inputs
}

func (c *referenceChecker) lookupTypeSchema(n *runtime.Node) *runtime.TypeSchema {
	libs := c.libraries[n.Composite]
	if libs == nil {
		return nil
	}
	lib := libs[n.Alias]
	if lib == nil || lib.Schema == nil {
		return nil
	}
	switch n.Kind {
	case runtime.NodeResource:
		return lib.Schema.Resources[n.Type]
	case runtime.NodeDataSource:
		return lib.Schema.DataSources[n.Type]
	case runtime.NodeAction:
		return lib.Schema.Actions[n.Type]
	}
	return nil
}

func (c *referenceChecker) scopeFor(n *runtime.Node) *typecheck.Scope {
	inputs := c.scopeInputs(n.Composite)
	scope := &typecheck.Scope{
		Inputs:         inputs,
		LookupNode:     c.lookupNodeFor(n.Composite),
		LookupAsset:    c.lookupAssetFor(n.Composite),
		LookupFunction: c.lookupFunctionFor(n.Composite),
		Observe:        c.observe,
	}
	scope.LookupLocal = c.lookupLocalFor(n.Composite, scope)
	return scope
}

// lookupFunctionFor resolves a qualified function call in the given
// scope to its declared signature, so the inferrer can check argument
// types and use the result type. @core resolves against the language's
// own table; a missing library or schema resolves nothing, leaving the
// call to infer Unknown.
func (c *referenceChecker) lookupFunctionFor(
	scope string,
) func(library, name string) (typecheck.FuncSig, bool) {
	return func(library, name string) (typecheck.FuncSig, bool) {
		if library == lang.CoreNamespace {
			sig, ok := runtime.CoreFunctionSigs()[name]
			return sig, ok
		}
		libs := c.libraries[scope]
		if libs == nil {
			return typecheck.FuncSig{}, false
		}
		lib := libs[library]
		if lib == nil || lib.Schema == nil {
			return typecheck.FuncSig{}, false
		}
		sig, ok := lib.Schema.Functions[name]
		return sig, ok
	}
}

// lookupLocalFor returns a resolver that infers the type of a local in
// the given scope. The local's expression is inferred against the same
// scope, so a local may read inputs, nodes, and other locals. Results
// are memoized; a local caught mid-inference (a cycle, already reported
// by the reference checker) yields Unknown rather than looping.
func (c *referenceChecker) lookupLocalFor(
	scope string,
	sc *typecheck.Scope,
) typecheck.LookupLocalFn {
	exprs := c.localExprsFor(scope)
	memo := map[string]typecheck.Type{}
	forcing := map[string]bool{}
	return func(name string) (typecheck.Type, bool) {
		expr, ok := exprs[name]
		if !ok {
			return typecheck.Type{}, false
		}
		if t, done := memo[name]; done {
			return t, true
		}
		if forcing[name] {
			return typecheck.TUnknown(), true
		}
		forcing[name] = true
		t := typecheck.Infer(expr, typecheck.TUnknown(), sc, lang.NewErrorList(0))
		delete(forcing, name)
		memo[name] = t
		return t, true
	}
}

func (c *referenceChecker) localExprsFor(scope string) map[string]lang.Expr {
	if scope == "" {
		if c.rootSyntax != nil {
			return syntaxLocalExprs(c.rootSyntax.Locals)
		}
		return nil
	}
	node, ok := c.dag.Nodes[scope]
	if !ok {
		return nil
	}
	if node.CompositeSyntaxBody == nil {
		return nil
	}
	return syntaxLocalExprs(node.CompositeSyntaxBody.Locals)
}

func syntaxLocalExprs(decls []syntax.LocalDecl) map[string]lang.Expr {
	out := map[string]lang.Expr{}
	for _, decl := range decls {
		out[decl.Name.Name] = decl.Value
	}
	return out
}

func (c *referenceChecker) scopeInputs(scope string) []typecheck.ObjectField {
	if scope == "" {
		if c.rootSyntax != nil {
			return c.syntaxInputFields("", c.rootSyntax.Inputs)
		}
		return nil
	}
	node, ok := c.dag.Nodes[scope]
	if !ok || node.CompositeSyntaxBody == nil {
		return nil
	}
	return c.syntaxInputFields(scope, node.CompositeSyntaxBody.Inputs)
}

func (c *referenceChecker) lookupNodeFor(scope string) typecheck.LookupNodeFn {
	return func(kind, alias, typ, name string) (typecheck.Type, bool) {
		ref := kind + "." + name
		if alias != "" || typ != "" {
			ref = kind + "." + alias + "." + typ + "." + name
		}
		node, ok := c.dag.Nodes[runtime.ScopeRef(ref, scope)]
		if !ok {
			return typecheck.Type{}, false
		}
		return c.nodeAttrType(node), true
	}
}

// compositeOutputTypes infers the types of a composite node's
// declared outputs in the composite's own scope, memoized per node.
// Inference runs with a discarded error list: the outputs block is
// already checked with the real one by checkOutputBodyTypes, so a
// reference to a broken output does not repeat the mistake at every
// read. A re-entrant lookup returns nil rather than recursing.
func (c *referenceChecker) compositeOutputTypes(node *runtime.Node) map[string]typecheck.Type {
	if c.compositeOutputs == nil {
		c.compositeOutputs = map[*runtime.Node]map[string]typecheck.Type{}
		c.forcingComposite = map[*runtime.Node]bool{}
	}
	if types, done := c.compositeOutputs[node]; done {
		return types
	}
	if c.forcingComposite[node] {
		return nil
	}
	c.forcingComposite[node] = true
	types := c.inferCompositeOutputs(node)
	delete(c.forcingComposite, node)
	c.compositeOutputs[node] = types
	return types
}

func (c *referenceChecker) inferCompositeOutputs(node *runtime.Node) map[string]typecheck.Type {
	s := &typecheck.Scope{
		Inputs:         c.scopeInputs(node.Address),
		LookupNode:     c.lookupNodeFor(node.Address),
		LookupAsset:    c.lookupAssetFor(node.Address),
		LookupFunction: c.lookupFunctionFor(node.Address),
	}
	s.LookupLocal = c.lookupLocalFor(node.Address, s)
	discard := lang.NewErrorList(0)
	if node.CompositeSyntaxBody == nil {
		return nil
	}
	return inferSyntaxOutputs(node.CompositeSyntaxBody.Outputs, s, discard)
}

func inferSyntaxOutputs(
	outputs []syntax.OutputDecl,
	s *typecheck.Scope,
	errs *lang.ErrorList,
) map[string]typecheck.Type {
	out := make(map[string]typecheck.Type, len(outputs))
	for _, decl := range outputs {
		expr := lang.OutputValueExpr(decl.Body)
		if expr == nil {
			out[decl.Name.Name] = typecheck.TUnknown()
			continue
		}
		out[decl.Name.Name] = typecheck.Infer(expr, typecheck.TUnknown(), s, errs)
	}
	return out
}

// nodeAttrType builds an Object Type describing what a node exposes to
// references: for a Go-backed leaf, its inputs laid under its outputs,
// matching the runtime merge so a reference to a plain input type-checks
// without the resource echoing it into its output struct. Outputs win on
// a name collision. goschema has already expanded nested struct types so
// the descender can walk through them. A composite node contributes an
// Object of its declared outputs with their inferred types.
func (c *referenceChecker) nodeAttrType(node *runtime.Node) typecheck.Type {
	if node == nil {
		return typecheck.TUnknown()
	}
	if node.IsComposite() {
		types := c.compositeOutputTypes(node)
		names := make([]string, 0, len(types))
		for name := range types {
			names = append(names, name)
		}
		slices.Sort(names)
		fields := make([]typecheck.ObjectField, 0, len(names))
		for _, name := range names {
			fields = append(fields, typecheck.ObjectField{
				Name: name,
				Type: types[name],
			})
		}
		return typecheck.TObject(fields)
	}
	libs := c.libraries[node.Composite]
	if libs == nil {
		return typecheck.TUnknown()
	}
	lib := libs[node.Alias]
	if lib == nil || lib.Schema == nil {
		return typecheck.TUnknown()
	}
	var ts *runtime.TypeSchema
	switch node.Kind {
	case runtime.NodeResource:
		ts = lib.Schema.Resources[node.Type]
	case runtime.NodeDataSource:
		ts = lib.Schema.DataSources[node.Type]
	case runtime.NodeAction:
		ts = lib.Schema.Actions[node.Type]
	}
	if ts == nil {
		return typecheck.TUnknown()
	}
	fields := make([]typecheck.ObjectField, 0, len(ts.Inputs)+len(ts.Outputs))
	at := make(map[string]int, len(ts.Inputs)+len(ts.Outputs))
	for name, t := range ts.Inputs {
		at[name] = len(fields)
		fields = append(fields, typecheck.ObjectField{Name: name, Type: t})
	}
	for name, t := range ts.Outputs {
		if i, ok := at[name]; ok {
			fields[i].Type = t
			continue
		}
		fields = append(fields, typecheck.ObjectField{Name: name, Type: t})
	}
	if len(fields) == 0 {
		return typecheck.TUnknown()
	}
	return typecheck.TObject(fields)
}

func (c *referenceChecker) checkBodyTypes(
	body lang.Expr,
	targets map[string]typecheck.Type,
	scope *typecheck.Scope,
	owner *runtime.Node,
) {
	obj, ok := body.(*lang.ObjectLit)
	if !ok {
		return
	}
	each := eachBindingFromBody(obj, scope, c.errs)
	fieldScope := scope
	if each != nil {
		s := *scope
		s.Each = each
		fieldScope = &s
	}
	for _, fld := range obj.Fields {
		if fld.Key.Kind == lang.FieldIdent && fld.Key.Name == "@trigger" {
			typecheck.Infer(fld.Value, typecheck.TUnknown(), fieldScope, c.errs)
			continue
		}
		key, ok := bodyFieldKey(fld.Key)
		if !ok {
			continue
		}
		target := typecheck.TUnknown()
		if targets != nil {
			t, ok := targets[key]
			if ok {
				target = t
			} else if c.openInputs(owner) {
				target = typecheck.TOpaque()
			} else if owner != nil {
				c.addf(fld.Key.S.Start,
					`unknown field %q on %s.%s`,
					key, owner.Alias, owner.Type)
				continue
			}
		}
		typecheck.Check(fld.Value, target, fieldScope, c.errs)
	}
}

func bodyFieldKey(k lang.FieldKey) (string, bool) {
	switch k.Kind {
	case lang.FieldIdent:
		if k.IsMeta() {
			return "", false
		}
		return k.Name, true
	case lang.FieldString:
		return k.String, true
	default:
		return "", false
	}
}

// eachBindingFromBody inspects an object literal for an @for-each
// meta key and returns the type pair bound by the iteration. The
// inferrer walks the @for-each value expression in the parent scope
// (no @each binding yet) so the typing reflects what the body sees
// during iteration.
func eachBindingFromBody(
	obj *lang.ObjectLit, scope *typecheck.Scope, errs *lang.ErrorList,
) *typecheck.EachBinding {
	for _, fld := range obj.Fields {
		if fld.Key.Kind != lang.FieldIdent || fld.Key.Name != "@for-each" {
			continue
		}
		t := typecheck.Infer(fld.Value, typecheck.TUnknown(), scope, errs)
		checkFanOutIterable(t, fld.Value.Span().Start, errs)
		return eachBindingFromType(t)
	}
	return nil
}

// checkFanOutIterable reports a node @for-each whose iterable can
// never fan out. The runtime iterates maps only, so each instance
// gets a stable key; the list error names the comprehension that
// builds the map, and a possibly-null iterable wants a fallback,
// since the runtime rejects null. An opaque iterable is closed off:
// iterating would read into a value that passes through unread.
func checkFanOutIterable(t typecheck.Type, pos lang.Position, errs *lang.ErrorList) {
	if t.Unwrap().Kind == typecheck.Opaque {
		errs.Addf(lang.ErrType, pos,
			"@for-each: iterable is opaque; declare its type, like map(...)")
		return
	}
	switch t.Kind {
	case typecheck.Unknown, typecheck.Map, typecheck.Object:
	case typecheck.Optional:
		switch t.Unwrap().Kind {
		case typecheck.Unknown, typecheck.Map, typecheck.Object,
			typecheck.List, typecheck.Tuple:
			errs.Addf(lang.ErrType, pos,
				"@for-each: iterable may be null; supply a fallback, like "+
					"m ?? {} (got %s)", t)
		default:
			errs.Addf(lang.ErrType, pos, "@for-each: iterable must be a map, got %s", t)
		}
	case typecheck.List, typecheck.Tuple:
		errs.Addf(lang.ErrType, pos,
			"@for-each: iterable must be a map, got %s; "+
				"turn a list into a map with { for n in ns : n => n }", t)
	default:
		errs.Addf(lang.ErrType, pos, "@for-each: iterable must be a map, got %s", t)
	}
}

func eachBindingFromType(t typecheck.Type) *typecheck.EachBinding {
	switch t.Kind {
	case typecheck.Map:
		value := typecheck.TUnknown()
		if t.Elem != nil {
			value = *t.Elem
		}
		return &typecheck.EachBinding{Key: typecheck.TString(), Value: value}
	case typecheck.Object:
		return &typecheck.EachBinding{
			Key:   typecheck.TString(),
			Value: typecheck.TUnknown(),
		}
	}
	return &typecheck.EachBinding{
		Key:   typecheck.TUnknown(),
		Value: typecheck.TUnknown(),
	}
}

// checkOutputBodyTypes walks the root and each composite's
// `outputs:` block. Output expressions have no declared target
// type, so the inferrer runs with TUnknown; the point is to let
// nested field references go through traverseSegments.
func (c *referenceChecker) checkOutputBodyTypes() {
	for _, scope := range c.bodyScopesInOrder() {
		if scope.body == nil {
			continue
		}
		c.checkSyntaxOutputsBlock(scope.body.Outputs, scope.address)
	}
}

func (c *referenceChecker) checkSyntaxOutputsBlock(outputs []syntax.OutputDecl, scope string) {
	s := c.outputScope(scope)
	for _, decl := range outputs {
		expr := lang.OutputValueExpr(decl.Body)
		if expr == nil {
			typecheck.Infer(decl.Body, typecheck.TUnknown(), s, c.errs)
			continue
		}
		typ := typecheck.Infer(expr, typecheck.TUnknown(), s, c.errs)
		if scope == "" && containsBytes(typ) {
			c.errs.Addf(
				lang.ErrType,
				expr.Span().Start,
				"factory output %q cannot return asset content",
				decl.Name.Name,
			)
		}
	}
}

func containsBytes(t typecheck.Type) bool {
	switch t.Kind {
	case typecheck.Bytes:
		return true
	case typecheck.List, typecheck.Map, typecheck.Optional:
		return t.Elem != nil && containsBytes(*t.Elem)
	case typecheck.Tuple, typecheck.Union:
		return slices.ContainsFunc(t.Elems, containsBytes)
	case typecheck.Object, typecheck.LibraryConfig:
		for _, field := range t.Fields {
			if containsBytes(field.Type) {
				return true
			}
		}
	}
	return false
}

func (c *referenceChecker) outputScope(scope string) *typecheck.Scope {
	s := &typecheck.Scope{
		Inputs:         c.scopeInputs(scope),
		LookupNode:     c.lookupNodeFor(scope),
		LookupAsset:    c.lookupAssetFor(scope),
		LookupFunction: c.lookupFunctionFor(scope),
		Observe:        c.observe,
	}
	s.LookupLocal = c.lookupLocalFor(scope, s)
	return s
}

// checkConstraintTypes runs the inferrer over each constraint's
// `when:` and `require:` expressions with TBoolean as the target so
// non-boolean predicates report a clear mismatch.
func (c *referenceChecker) checkConstraintTypes() {
	for _, scope := range c.bodyScopesInOrder() {
		if scope.body == nil {
			continue
		}
		c.checkSyntaxConstraintTypesBlock(scope.body.Constraints, scope.address)
	}
}

func (c *referenceChecker) checkSyntaxConstraintTypesBlock(
	decls []syntax.ConstraintDecl, scope string,
) {
	values := make([]lang.Expr, 0, len(decls))
	for _, decl := range decls {
		values = append(values, decl.Value)
	}
	c.checkConstraintTypeExprs(values, scope)
}

func (c *referenceChecker) checkConstraintTypeExprs(values []lang.Expr, scope string) {
	// Constraints evaluate with MissingAsNull, so navigating into a
	// possibly-null input reads as null there instead of failing; the
	// checker mirrors that mode.
	s := &typecheck.Scope{
		Inputs:         c.scopeInputs(scope),
		LookupNode:     c.lookupNodeFor(scope),
		LookupAsset:    c.lookupAssetFor(scope),
		LookupFunction: c.lookupFunctionFor(scope),
		MissingAsNull:  true,
		Observe:        c.observe,
	}
	for _, e := range values {
		obj, ok := e.(*lang.ObjectLit)
		if !ok {
			continue
		}
		entryScope := s
		if forEach := constraintForEach(obj); forEach != nil {
			if arr, ok := forEach.(*lang.ArrayLit); ok {
				withBindings := *s
				binds := make(map[string]typecheck.Type, len(s.Bindings)+len(arr.Elements))
				maps.Copy(binds, s.Bindings)
				withBindings.Bindings = binds
				for _, el := range arr.Elements {
					lvl, ok := el.(*lang.ObjectLit)
					if !ok || len(lvl.Fields) != 1 || lvl.Fields[0].Key.Kind != lang.FieldIdent {
						continue
					}
					f := lvl.Fields[0]
					if !strings.HasPrefix(f.Key.Name, "@") || f.Key.Name == "@each" {
						continue
					}
					t := typecheck.Infer(f.Value, typecheck.TUnknown(), &withBindings, c.errs)
					if chainedConstraintIterable(f.Value, binds) {
						checkConstraintIterable(t, f.Value.Span().Start, c.errs)
					}
					eb := eachBindingFor(t.Unwrap())
					binds[f.Key.Name] = typecheck.TObject([]typecheck.ObjectField{
						{Name: "key", Type: eb.Key},
						{Name: "value", Type: eb.Value},
					})
				}
				entryScope = &withBindings
			} else {
				withEach := *s
				t := typecheck.Infer(forEach, typecheck.TUnknown(), s, c.errs)
				if bareConstraintIterable(forEach) {
					checkConstraintIterable(t, forEach.Span().Start, c.errs)
				}
				withEach.Each = eachBindingFor(t)
				entryScope = &withEach
			}
		}
		// The runtime only evaluates require when when held, so a null
		// test in when narrows the references require reads.
		var whenExpr, requireExpr lang.Expr
		for _, fld := range obj.Fields {
			if fld.Key.Kind != lang.FieldIdent {
				continue
			}
			switch fld.Key.Name {
			case "when":
				whenExpr = fld.Value
			case "require":
				requireExpr = fld.Value
			}
		}
		if whenExpr != nil {
			typecheck.Check(whenExpr, typecheck.TBoolean(), entryScope, c.errs)
		}
		if requireExpr != nil {
			requireScope := entryScope
			if whenExpr != nil {
				requireScope = typecheck.NarrowedWhere(entryScope, whenExpr)
			}
			typecheck.Check(requireExpr, typecheck.TBoolean(), requireScope, c.errs)
		}
	}
}

// bareConstraintIterable reports whether a constraint @for-each value
// gets the iterable kind check. The chained form (an array of level
// objects) validates its levels elsewhere, and a dot path rooted
// outside input already failed the inputs-only rule, so typing it on
// top would report the same mistake twice.
func bareConstraintIterable(forEach lang.Expr) bool {
	switch fe := forEach.(type) {
	case *lang.ArrayLit:
		return false
	case *lang.DotPath:
		return fe.Root == nil || fe.Root.Name == "input"
	}
	return true
}

func chainedConstraintIterable(forEach lang.Expr, binds map[string]typecheck.Type) bool {
	if dp, ok := forEach.(*lang.DotPath); ok && dp.Root != nil {
		if dp.Root.Name == "input" {
			return true
		}
		_, bound := binds[dp.Root.Name]
		return bound
	}
	return true
}

// checkConstraintIterable reports a bare constraint @for-each whose
// iterable is not a non-null list or map, the kinds the predicate runtime
// iterates. Optional iterables must use an explicit fallback expression.
// An opaque iterable is closed off: iterating would read into a value
// that passes through unread.
func checkConstraintIterable(t typecheck.Type, pos lang.Position, errs *lang.ErrorList) {
	if t.Unwrap().Kind == typecheck.Opaque {
		errs.Addf(lang.ErrType, pos,
			"@for-each: iterable is opaque; declare its type, like list(...) or map(...)")
		return
	}
	if t.Kind == typecheck.Optional {
		switch t.Unwrap().Kind {
		case typecheck.Unknown, typecheck.List,
			typecheck.Map, typecheck.Object, typecheck.Tuple:
			errs.Addf(lang.ErrType, pos,
				"@for-each: iterable may be null; write a fallback, like "+
					"xs ?? [] (got %s)", t)
			return
		}
	}
	switch t.Kind {
	case typecheck.Unknown, typecheck.List,
		typecheck.Map, typecheck.Object, typecheck.Tuple:
		return
	}
	errs.Addf(lang.ErrType, pos, "@for-each: iterable must be a list or a map, got %s", t)
}

// eachBindingFor maps an @for-each iterable's inferred type onto the
// @each binding: a list binds an integer key and the element type, a
// map binds a string key and the value type, anything else binds
// Unknown so the entry still checks without claiming a type.
func eachBindingFor(iterable typecheck.Type) *typecheck.EachBinding {
	switch iterable.Kind {
	case typecheck.List:
		if iterable.Elem != nil {
			return &typecheck.EachBinding{Key: typecheck.TInteger(), Value: *iterable.Elem}
		}
	case typecheck.Map:
		if iterable.Elem != nil {
			return &typecheck.EachBinding{Key: typecheck.TString(), Value: *iterable.Elem}
		}
	case typecheck.Object:
		return &typecheck.EachBinding{Key: typecheck.TString(), Value: typecheck.TUnknown()}
	case typecheck.Tuple:
		return &typecheck.EachBinding{Key: typecheck.TInteger(), Value: typecheck.TUnknown()}
	}
	return &typecheck.EachBinding{Key: typecheck.TUnknown(), Value: typecheck.TUnknown()}
}

func (c *referenceChecker) openInputs(n *runtime.Node) bool {
	if n == nil || n.IsComposite() {
		return false
	}
	schema := c.lookupTypeSchema(n)
	return schema != nil && schema.InputsOpen
}
