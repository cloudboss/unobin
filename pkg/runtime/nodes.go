package runtime

import (
	"fmt"
	"time"

	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
)

// NodeKind identifies a node's namespace.
type NodeKind string

// Category identifies an addressable node's namespace.
type Category = NodeKind

const (
	NodeResource      Category = "resource"
	NodeDataSource    Category = "data-source"
	NodeAction        Category = "action"
	NodeOutput        Category = "output"
	NodeLibraryConfig Category = "library-config"
)

// Node is one addressable element of a stack: a single resource instance,
// data source, action, output, or composite call site. Address is the
// dotted form the language uses to reference the node from elsewhere,
// such as `resource.app`, `data-source.image`, `action.deploy`, or
// `output.cluster-arn`.
// Body is the source expression: an ObjectLit for resources, data
// sources, actions, and composites; any Expr for outputs.
//
// A node inside a composite stores the call site address in Composite so
// the runtime evaluates its body against the composite's scope rather
// than the root. Its address looks like `resource.app/resource.inner`,
// with the call site as a prefix joined by a single `/`. For a composite
// that itself calls another composite the chain continues:
// `resource.outer/resource.inner/resource.leaf`, and each node's
// Composite names its direct enclosing call site.
//
// CompositeSyntaxBody, AssetSetID, Libraries, and LibraryConfigSchemas are set
// only on a composite boundary (the call site node), and IsComposite reports
// that case. Libraries is the composite's resolved import table; the runtime
// resolves composite-internal node lookups against this map rather than the
// stack root's, so a composite can be reused without the caller importing every
// library it transitively uses.
type Node struct {
	Address              string
	Kind                 Category
	Alias                string
	LibraryPath          string
	Type                 string
	Name                 string
	Body                 lang.Expr
	Composite            string
	CompositeSyntaxBody  *syntax.FactoryBody
	AssetSetID           string
	Libraries            map[string]*Library
	LibraryConfigSchemas map[string]LibraryConfigSchema

	ForEach lang.Expr

	// LockName is the value of a node body's `@lock:` field. Two nodes
	// sharing a non-empty LockName cannot run in parallel under apply's
	// scheduler, even on unrelated DAG branches. Empty means the node is
	// not under a named lock. It applies to any category; since the
	// scheduler only runs nodes in parallel at apply, a lock has no
	// effect on a data source whose inputs are known and read at plan.
	LockName string

	// Timeout is the parsed value of a node body's `@timeout:` field: a
	// limit on how long the node's apply step may run. Zero means no
	// limit. On expiry the step's context is cancelled and the step
	// fails like any other apply error. Like @lock it only bites at
	// apply, so it does not bound a data source read at plan.
	Timeout time.Duration

	// Nonpersistent marks a data-source node (primitive or composite) whose
	// read results are kept only for the current operation and excluded from
	// saved plans and state snapshots.
	Nonpersistent bool
}

// Category returns the node's namespace from its public Kind field.
func (n *Node) Category() Category {
	return n.Kind
}

// Export returns the selected library export from the public Type field.
func (n *Node) Export() string {
	return n.Type
}

// IsComposite reports whether the node is a composite call site (a
// boundary) rather than a primitive leaf. A boundary has its own Kind
// (the call site's resource/data/action category) just like a leaf; what
// sets it apart is the composite body populated only on boundaries.
func (n *Node) IsComposite() bool {
	return n != nil && n.CompositeSyntaxBody != nil
}

// ExtractSyntaxNodes walks a typed factory or composite body and returns
// every addressable node in source order. The body is assumed to be
// validated.
func ExtractSyntaxNodes(body syntax.FactoryBody, libs map[string]*Library) []*Node {
	return extractSyntaxNodes(body, "", libs)
}

func extractSyntaxNodes(body syntax.FactoryBody, parent string, libs map[string]*Library) []*Node {
	var nodes []*Node
	nodes = append(nodes, extractSyntaxCategory(body.Resources, NodeResource, parent, libs)...)
	nodes = append(nodes, extractSyntaxCategory(body.Data, NodeDataSource, parent, libs)...)
	nodes = append(nodes, extractSyntaxCategory(body.Actions, NodeAction, parent, libs)...)
	nodes = append(nodes, extractSyntaxLibraryConfigs(body.LibraryConfigs, parent)...)
	if parent == "" {
		nodes = append(nodes, extractSyntaxOutputs(body.Outputs)...)
	}
	return nodes
}

func extractSyntaxCategory(
	decls []syntax.NodeDecl,
	category Category,
	parent string,
	libs map[string]*Library,
) []*Node {
	out := make([]*Node, 0, len(decls))
	for _, decl := range decls {
		alias := decl.Selector.Alias.Name
		libraryPath := libraryPathForAlias(libs, alias)
		export := decl.Selector.Export.Name
		name := decl.Name.Name
		addr := composeNameAddress(parent, category, name)
		if composite := lookupComposite(libs, alias, category, export); composite != nil {
			out = append(out, expandSyntaxComposite(addr, parent,
				alias, libraryPath, export, name, category, decl.Body, composite)...)
			continue
		}
		node := &Node{
			Address:       addr,
			Kind:          category,
			Alias:         alias,
			LibraryPath:   libraryPath,
			Type:          export,
			Name:          name,
			Body:          decl.Body,
			Composite:     parent,
			ForEach:       extractForEach(decl.Body),
			LockName:      extractLockName(decl.Body),
			Timeout:       extractTimeout(decl.Body),
			Nonpersistent: category == NodeDataSource && extractNonpersistent(decl.Body),
		}
		out = append(out, node)
	}
	return out
}

// extractLockName reads `@lock: 'name'` from a node body. The value
// must be a string literal; anything else yields the empty string (the
// validator catches the error elsewhere).
func extractLockName(body lang.Expr) string {
	obj, ok := body.(*lang.ObjectLit)
	if !ok {
		return ""
	}
	for _, fld := range obj.Fields {
		if fld.Key.Kind != lang.FieldIdent || fld.Key.Name != "@lock" {
			continue
		}
		s, ok := fld.Value.(*lang.StringLit)
		if !ok {
			return ""
		}
		return s.Value
	}
	return ""
}

// extractTimeout reads `@timeout: '30s'` from a node body and returns the
// parsed duration, or 0 when the body has none. A non-string value or an
// unparseable duration also yields 0; the validator reports a malformed
// value at compile, so a body that reaches here either has no @timeout or
// a well-formed one.
func extractTimeout(body lang.Expr) time.Duration {
	obj, ok := body.(*lang.ObjectLit)
	if !ok {
		return 0
	}
	for _, fld := range obj.Fields {
		if fld.Key.Kind != lang.FieldIdent || fld.Key.Name != "@timeout" {
			continue
		}
		s, ok := fld.Value.(*lang.StringLit)
		if !ok {
			return 0
		}
		d, err := time.ParseDuration(s.Value)
		if err != nil {
			return 0
		}
		return d
	}
	return 0
}

// extractForEach returns the iterable expression from a body's
// `@for-each:` field, or nil if the body has none. Non-object bodies
// (which the validator rejects elsewhere) yield nil too.
func extractForEach(body lang.Expr) lang.Expr {
	obj, ok := body.(*lang.ObjectLit)
	if !ok {
		return nil
	}
	for _, fld := range obj.Fields {
		if fld.Key.Kind == lang.FieldIdent && fld.Key.Name == "@for-each" {
			return fld.Value
		}
	}
	return nil
}

func extractNonpersistent(body lang.Expr) bool {
	obj, ok := body.(*lang.ObjectLit)
	if !ok {
		return false
	}
	for _, fld := range obj.Fields {
		if fld.Key.Kind != lang.FieldIdent || fld.Key.Name != "@persist" {
			continue
		}
		b, ok := fld.Value.(*lang.BoolLit)
		if !ok {
			return false
		}
		return !b.Value
	}
	return false
}

func libraryPathForAlias(libs map[string]*Library, alias string) string {
	if libs == nil {
		return ""
	}
	lib := libs[alias]
	if lib == nil {
		return ""
	}
	return lib.LibraryPath
}

func lookupComposite(
	libs map[string]*Library, alias string, category Category, export string,
) *CompositeType {
	if libs == nil {
		return nil
	}
	lib, ok := libs[alias]
	if !ok || lib == nil {
		return nil
	}
	composite := lib.Composite(category, export)
	if composite == nil || composite.SyntaxBody == nil {
		return nil
	}
	return composite
}

func expandSyntaxComposite(callSiteAddr, parent, alias, libraryPath, export, name string,
	category Category, args lang.Expr, composite *CompositeType) []*Node {
	out := []*Node{{
		Address:              callSiteAddr,
		Kind:                 category,
		Alias:                alias,
		LibraryPath:          libraryPath,
		Type:                 export,
		Name:                 name,
		Body:                 args,
		Composite:            parent,
		CompositeSyntaxBody:  composite.SyntaxBody,
		AssetSetID:           composite.AssetSetID,
		Libraries:            composite.Libraries,
		LibraryConfigSchemas: composite.LibraryConfigSchemas,
		ForEach:              extractForEach(args),
		Nonpersistent:        category == NodeDataSource && extractNonpersistent(args),
	}}
	out = append(out, extractSyntaxNodes(*composite.SyntaxBody, callSiteAddr, composite.Libraries)...)
	return out
}

func libraryConfigNodeAddress(scope string, alias string) string {
	return joinAddress(scope, "library-config."+alias)
}

func libraryConfigNode(
	nodes map[string]*Node,
	scope string,
	alias string,
) (string, bool) {
	addr := libraryConfigNodeAddress(scope, alias)
	n, ok := nodes[addr]
	if ok && n.Category() == NodeLibraryConfig && n.Alias == alias {
		return addr, true
	}
	return "", false
}

func extractSyntaxLibraryConfigs(
	decls []syntax.LibraryConfigDecl,
	parent string,
) []*Node {
	out := make([]*Node, 0, len(decls))
	for _, decl := range decls {
		alias := decl.Alias.Name
		out = append(out, &Node{
			Address:   libraryConfigNodeAddress(parent, alias),
			Kind:      NodeLibraryConfig,
			Alias:     alias,
			Name:      alias,
			Body:      decl.Value,
			Composite: parent,
		})
	}
	return out
}

func extractSyntaxOutputs(decls []syntax.OutputDecl) []*Node {
	out := make([]*Node, 0, len(decls))
	for _, decl := range decls {
		inner := lang.OutputValueExpr(decl.Body)
		if inner == nil {
			continue
		}
		out = append(out, &Node{
			Address: "output." + decl.Name.Name,
			Kind:    NodeOutput,
			Name:    decl.Name.Name,
			Body:    inner,
		})
	}
	return out
}

func composeNameAddress(parent string, category Category, name string) string {
	return joinAddress(parent, fmt.Sprintf("%s.%s", category, name))
}

func joinAddress(parent, local string) string {
	if parent == "" {
		return local
	}
	return parent + "/" + local
}
