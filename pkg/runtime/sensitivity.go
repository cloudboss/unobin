package runtime

import (
	"slices"

	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
)

// sensitivityAnalyzer decides whether an expression reads any
// sensitive source. Sources are sensitive when their declaration
// says so: stack inputs with `@sensitive: true`, library output
// fields tagged `ub:",sensitive"`, and composite outputs that
// either carry `@sensitive: true` on the wrapper or propagate from
// a sensitive source themselves.
//
// Per-composite analysis is memoized so a stack with many call
// sites of the same composite type pays the inference cost once.
type syntaxSensKey struct {
	body     *syntax.FactoryBody
	scope    string
	hasNodes bool
}

type sensitivityAnalyzer struct {
	rootInputs     map[string]bool
	rootLocals     map[string]lang.Expr
	rootMods       map[string]*Library
	dag            *DAG
	syntaxCache    map[syntaxSensKey]*compositeSensitivity
	analyzingNodes map[string]bool
}

type compositeSensitivity struct {
	inputs  map[string]bool
	outputs map[string]bool
}

// RootSensitiveOutputs reports root output names whose values must be masked.
func RootSensitiveOutputs(
	body syntax.FactoryBody,
	libs map[string]*Library,
	dag *DAG,
) map[string]bool {
	out := map[string]bool{}
	an := newSensitivityAnalyzerFromSource(nil, &body, libs, dag)
	scope := an.scopeFor("")
	for _, decl := range body.Outputs {
		if sensitiveDecl(decl.Body) {
			out[decl.Name.Name] = true
			continue
		}
		inner := lang.OutputValueExpr(decl.Body)
		if inner != nil && an.exprSensitive(inner, scope) {
			out[decl.Name.Name] = true
		}
	}
	return out
}

// sensScope bundles what a body's references resolve against while
// deciding sensitivity: the sensitive input names, the library table,
// the scope's `locals:` declarations (so a `local.X` can be followed
// to its expression), and a guard set that breaks cyclic locals.
type sensScope struct {
	inputs        map[string]bool
	libs          map[string]*Library
	locals        map[string]lang.Expr
	nodes         map[string]*Node
	scope         string
	forcing       map[string]bool
	eachSensitive bool
}

func newSensScope(
	inputs map[string]bool,
	libs map[string]*Library,
	locals map[string]lang.Expr,
	nodes map[string]*Node,
	scope string,
) *sensScope {
	return &sensScope{
		inputs:  inputs,
		libs:    libs,
		locals:  locals,
		nodes:   nodes,
		scope:   scope,
		forcing: map[string]bool{},
	}
}

func newSensitivityAnalyzer(
	_ *lang.File, rootMods map[string]*Library, dag *DAG,
) *sensitivityAnalyzer {
	return newSensitivityAnalyzerFromSource(nil, nil, rootMods, dag)
}

func (e *Executor) sensitivityAnalyzer() *sensitivityAnalyzer {
	if e == nil {
		return newSensitivityAnalyzer(nil, nil, nil)
	}
	return newSensitivityAnalyzerFromSource(nil, e.SyntaxSource, e.Libraries, e.DAG)
}

func newSensitivityAnalyzerFromSource(
	_ *lang.File,
	rootSyntax *syntax.FactoryBody,
	rootMods map[string]*Library,
	dag *DAG,
) *sensitivityAnalyzer {
	rootInputs := map[string]bool{}
	rootLocals := map[string]lang.Expr{}
	if rootSyntax != nil {
		rootInputs = syntaxInputsSensitive(rootSyntax.Inputs)
		rootLocals = syntaxLocalMap(rootSyntax.Locals)
	}
	return &sensitivityAnalyzer{
		rootInputs:     rootInputs,
		rootLocals:     rootLocals,
		rootMods:       rootMods,
		dag:            dag,
		syntaxCache:    map[syntaxSensKey]*compositeSensitivity{},
		analyzingNodes: map[string]bool{},
	}
}

// sensitiveInputs walks every field of an object-literal body and
// returns the kebab-case field names whose value expression reads
// from any sensitive source. The body's enclosing scope is named
// by compositeAddr: empty for the root, or the template address of
// a composite call site for an internal node.
func (s *sensitivityAnalyzer) sensitiveInputs(body lang.Expr, compositeAddr string) []string {
	obj, ok := body.(*lang.ObjectLit)
	if !ok {
		return nil
	}
	sc := s.scopeFor(compositeAddr)
	fieldScope := sc
	for _, fld := range obj.Fields {
		if fld.Key.Kind == lang.FieldIdent && fld.Key.Name == "@for-each" {
			if s.exprSensitive(fld.Value, sc) {
				copied := *sc
				copied.eachSensitive = true
				fieldScope = &copied
			}
			break
		}
	}
	var names []string
	for _, fld := range obj.Fields {
		name, ok := sensitivityFieldName(fld.Key)
		if !ok {
			continue
		}
		if s.exprSensitive(fld.Value, fieldScope) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	slices.Sort(names)
	return names
}

func sensitivityFieldName(k lang.FieldKey) (string, bool) {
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

func (s *sensitivityAnalyzer) stepSensitiveInputs(n *Node) []string {
	if n == nil {
		return nil
	}
	names := map[string]bool{}
	if n.IsComposite() {
		if cs := s.compositeSensitivity(n); cs != nil {
			for name := range cs.inputs {
				names[name] = true
			}
		}
	} else if ts := s.primitiveTypeSchema(n); ts != nil {
		for _, name := range ts.SensitiveInputs {
			names[name] = true
		}
	}
	for _, name := range s.sensitiveInputs(n.Body, n.Composite) {
		names[name] = true
	}
	if len(names) == 0 {
		return nil
	}
	out := make([]string, 0, len(names))
	for name := range names {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

// sensitiveOutputs returns the kebab-case output field names this
// node exposes as sensitive. For a primitive resource, data source,
// or action it comes from the library schema's tagged fields; for a
// composite call site it comes from the composite type's analyzed
// outputs (declared `@sensitive` plus propagation).
func (s *sensitivityAnalyzer) sensitiveOutputs(n *Node) []string {
	if n.IsComposite() {
		cs := s.compositeSensitivity(n)
		if cs == nil {
			return nil
		}
		names := make([]string, 0, len(cs.outputs))
		for name := range cs.outputs {
			names = append(names, name)
		}
		slices.Sort(names)
		return names
	}
	ts := s.primitiveTypeSchema(n)
	if ts == nil {
		return nil
	}
	return slices.Clone(ts.SensitiveOutputs)
}

func (s *sensitivityAnalyzer) primitiveTypeSchema(n *Node) *TypeSchema {
	if n == nil || n.IsComposite() {
		return nil
	}
	libs, _ := s.libsForNode(n)
	lib := libs[n.Alias]
	if lib == nil || lib.Schema == nil {
		return nil
	}
	return lib.Schema.ForType(n.Category(), n.Export())
}

// libsForNode returns the libraries table that resolves the node's
// import alias. Root nodes use the analyzer's rootMods; nodes
// inside a composite use the call-site boundary's Libraries.
func (s *sensitivityAnalyzer) libsForNode(n *Node) (map[string]*Library, *Node) {
	if n.Composite == "" {
		return s.rootMods, nil
	}
	if s.dag == nil {
		return nil, nil
	}
	boundary := s.dag.Nodes[declarationAddress(n.Composite)]
	return librariesForNode(s.dag, s.rootMods, n), boundary
}

// scopeFor returns the sensitive-inputs set and libraries table to
// resolve references against when analyzing inside the named
// composite call site. The root scope returns the analyzer's
// rootInputs and rootMods.
func (s *sensitivityAnalyzer) scopeFor(compositeAddr string) *sensScope {
	if compositeAddr == "" {
		return newSensScope(s.rootInputs, s.rootMods, s.rootLocals, s.dagNodes(), "")
	}
	tmpl := declarationAddress(compositeAddr)
	if s.dag == nil {
		return newSensScope(nil, nil, nil, nil, tmpl)
	}
	boundary, ok := s.dag.Nodes[tmpl]
	if !ok {
		return newSensScope(nil, nil, nil, s.dagNodes(), tmpl)
	}
	cs := s.compositeSensitivity(boundary)
	if cs == nil {
		return newSensScope(nil, boundary.Libraries, nil, s.dagNodes(), tmpl)
	}
	return newSensScope(cs.inputs, boundary.Libraries,
		compositeLocalExprs(boundary), s.dagNodes(), tmpl)
}

func (s *sensitivityAnalyzer) dagNodes() map[string]*Node {
	if s.dag == nil {
		return nil
	}
	return s.dag.Nodes
}

// compositeSensitivity returns the analyzed sensitivity facts for
// a composite call site's type: which of its declared inputs are
// sensitive, and which of its outputs are sensitive after merging
// declared `@sensitive: true` wrappers with propagation from
// sensitive sources. Results are cached by composite body because
// every call site of the same composite type shares the same source.
func (s *sensitivityAnalyzer) compositeSensitivity(boundary *Node) *compositeSensitivity {
	if boundary == nil {
		return nil
	}
	var callSensitive []string
	if boundary.Body != nil && !s.analyzingNodes[boundary.Address] {
		s.analyzingNodes[boundary.Address] = true
		callSensitive = s.sensitiveInputs(boundary.Body, boundary.Composite)
		delete(s.analyzingNodes, boundary.Address)
	}
	return s.syntaxCompositeSensitivity(
		boundary.CompositeSyntaxBody,
		boundary.Libraries,
		s.dagNodes(),
		boundary.Address,
		callSensitive,
	)
}

func (s *sensitivityAnalyzer) syntaxCompositeSensitivity(
	body *syntax.FactoryBody,
	libs map[string]*Library,
	nodes map[string]*Node,
	scope string,
	extraSensitiveInputs []string,
) *compositeSensitivity {
	if body == nil {
		return nil
	}
	key := syntaxSensKey{body: body, scope: scope, hasNodes: nodes != nil}
	if cached, ok := s.syntaxCache[key]; ok {
		return cached
	}
	inputs := syntaxInputsSensitive(body.Inputs)
	for _, name := range extraSensitiveInputs {
		inputs[name] = true
	}
	cs := &compositeSensitivity{
		inputs:  inputs,
		outputs: map[string]bool{},
	}
	s.syntaxCache[key] = cs
	sc := newSensScope(cs.inputs, libs, syntaxLocalMap(body.Locals), nodes, scope)
	for _, decl := range body.Outputs {
		name := decl.Name.Name
		if sensitiveDecl(decl.Body) {
			cs.outputs[name] = true
			continue
		}
		inner := lang.OutputValueExpr(decl.Body)
		if inner == nil {
			continue
		}
		if s.exprSensitive(inner, sc) {
			cs.outputs[name] = true
		}
	}
	return cs
}

func syntaxInputsSensitive(decls []syntax.InputDecl) map[string]bool {
	out := map[string]bool{}
	for _, decl := range decls {
		if sensitiveDecl(decl.Body) {
			out[decl.Name.Name] = true
		}
	}
	return out
}

func sensitiveDecl(obj *lang.ObjectLit) bool {
	if obj == nil {
		return false
	}
	for _, fld := range obj.Fields {
		if fld.Key.Kind != lang.FieldIdent || fld.Key.Name != "@sensitive" {
			continue
		}
		b, ok := fld.Value.(*lang.BoolLit)
		return ok && b.Value
	}
	return false
}

// exprSensitive walks an expression and returns true on the first
// dot path that points to a sensitive source under the given scope.
func (s *sensitivityAnalyzer) exprSensitive(e lang.Expr, sc *sensScope) bool {
	if e == nil {
		return false
	}
	sensitive := false
	lang.ScanExpr(e, lang.ScanCallbacks{
		DotPath: func(dp *lang.DotPath, _ lang.ScanContext) lang.ScanDecision {
			if s.dotPathSensitive(dp, sc) {
				sensitive = true
				return lang.ScanStop
			}
			return lang.ScanContinue
		},
	})
	return sensitive
}

func (s *sensitivityAnalyzer) dotPathSensitive(dp *lang.DotPath, sc *sensScope) bool {
	switch dp.Root.Name {
	case "input":
		if len(dp.Segments) == 0 {
			return len(sc.inputs) > 0
		}
		if name := segmentFieldName(dp.Segments[0]); name != "" {
			return sc.inputs[name]
		}
		return len(sc.inputs) > 0
	case "@each":
		return sc.eachSensitive && len(dp.Segments) > 0 &&
			(dp.Segments[0].Name == "value" || dp.Segments[0].Name == "key")
	case "local":
		return s.localSensitive(dp, sc)
	case "resource", "data-source", "action":
		if sc.nodes != nil {
			if match, ok := RefMatchInScope(dp, sc.nodes, sc.scope); ok {
				target := sc.nodes[match.Address]
				field := referencedNodeField(dp.Segments[match.Segments:], target != nil && target.ForEach != nil)
				return s.nodeFieldSensitive(sc.libs, target, dp.Root.Name, field)
			}
		}
		if len(dp.Segments) < 4 {
			return false
		}
		alias := dp.Segments[0].Name
		typ := dp.Segments[1].Name
		field := referencedNodeField(dp.Segments[3:], false)
		return s.libraryFieldSensitive(sc.libs[alias], dp.Root.Name, typ, field)
	}
	return false
}

func (s *sensitivityAnalyzer) nodeFieldSensitive(
	libs map[string]*Library,
	n *Node,
	root string,
	field string,
) bool {
	if n == nil {
		return false
	}
	if field == "" {
		return s.nodeHasAnySensitiveField(libs, n, root)
	}
	if n.IsComposite() {
		cs := s.compositeSensitivity(n)
		return cs != nil && (cs.outputs[field] || cs.inputs[field])
	}
	if s.libraryFieldSensitive(libs[n.Alias], root, n.Export(), field) {
		return true
	}
	if n.Body != nil && !s.analyzingNodes[n.Address] {
		s.analyzingNodes[n.Address] = true
		propagated := s.sensitiveInputs(n.Body, n.Composite)
		delete(s.analyzingNodes, n.Address)
		return slices.Contains(propagated, field)
	}
	return false
}

func (s *sensitivityAnalyzer) nodeHasAnySensitiveField(
	libs map[string]*Library,
	n *Node,
	root string,
) bool {
	if n.IsComposite() {
		cs := s.compositeSensitivity(n)
		return cs != nil && (len(cs.outputs) > 0 || len(cs.inputs) > 0)
	}
	if ts := s.primitiveTypeSchema(n); ts != nil &&
		(len(ts.SensitiveInputs) > 0 || len(ts.SensitiveOutputs) > 0) {
		return true
	}
	if n.Body != nil && !s.analyzingNodes[n.Address] {
		s.analyzingNodes[n.Address] = true
		propagated := s.sensitiveInputs(n.Body, n.Composite)
		delete(s.analyzingNodes, n.Address)
		return len(propagated) > 0
	}
	return false
}

func (s *sensitivityAnalyzer) libraryFieldSensitive(
	lib *Library,
	root string,
	typ string,
	field string,
) bool {
	if lib == nil || typ == "" || field == "" {
		return false
	}
	switch root {
	case "resource":
		if comp, ok := lib.ResourceComposites[typ]; ok {
			return s.compositeTypeOutputs(comp)[field]
		}
	case "data-source":
		if comp, ok := lib.DataComposites[typ]; ok {
			return s.compositeTypeOutputs(comp)[field]
		}
	case "action":
		if comp, ok := lib.ActionComposites[typ]; ok {
			return s.compositeTypeOutputs(comp)[field]
		}
	}
	if lib.Schema == nil {
		return false
	}
	var ts *TypeSchema
	switch root {
	case "resource":
		ts = lib.Schema.Resources[typ]
	case "data-source":
		ts = lib.Schema.DataSources[typ]
	case "action":
		ts = lib.Schema.Actions[typ]
	}
	if ts == nil {
		return false
	}
	// A leaf's inputs are referenceable too (mergeAttrs), so a
	// sensitive input masks a reader the same way a sensitive output
	// does. Checked as a union: either side marks the field secret.
	return slices.Contains(ts.SensitiveOutputs, field) ||
		slices.Contains(ts.SensitiveInputs, field)
}

// localSensitive reports whether a `local.<name>` reference reads a
// sensitive source. Only the sub-expressions the navigation actually
// reads are analyzed, so reading a non-sensitive field of a local is
// not masked just because a sibling field is sensitive; see
// narrowLocal. Each sub-expression is analyzed in the same scope,
// following one local into another. The scope's guard set stops a
// cyclic locals block from looping; such a cycle is a compile error
// reported elsewhere.
func (s *sensitivityAnalyzer) localSensitive(dp *lang.DotPath, sc *sensScope) bool {
	if len(dp.Segments) == 0 || dp.Segments[0].Name == "" {
		return false
	}
	name := dp.Segments[0].Name
	if sc.forcing[name] {
		return false
	}
	expr, ok := sc.locals[name]
	if !ok {
		return false
	}
	sc.forcing[name] = true
	defer delete(sc.forcing, name)
	for _, narrowed := range narrowLocal(expr, dp.Segments[1:]) {
		if s.exprSensitive(narrowed, sc) {
			return true
		}
	}
	return false
}

// compositeTypeOutputs returns the sensitive output names of a
// composite type registered as a CompositeType (not via a DAG call
// site). Used when a body expression references
// `resource.<alias>.<composite-type>.<name>.<field>` and we need
// to know whether <field> is sensitive on that composite.
func (s *sensitivityAnalyzer) compositeTypeOutputs(ct *CompositeType) map[string]bool {
	if ct == nil {
		return nil
	}
	cs := s.syntaxCompositeSensitivity(ct.SyntaxBody, ct.Libraries, nil, "", nil)
	if cs == nil {
		return nil
	}
	return cs.outputs
}

// Sensitivity is declared on the top-level field, after any instance index.
func referencedNodeField(segments []lang.DotSegment, forEach bool) string {
	if forEach && len(segments) > 0 && segments[0].Name == "" && segments[0].Index != nil {
		segments = segments[1:]
	}
	for _, segment := range segments {
		if name := segmentFieldName(segment); name != "" {
			return name
		}
	}
	return ""
}

func segmentFieldName(segment lang.DotSegment) string {
	if segment.Name != "" {
		return segment.Name
	}
	if lit, ok := segment.Index.(*lang.StringLit); ok {
		return lit.Value
	}
	return ""
}
