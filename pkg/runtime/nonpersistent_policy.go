package runtime

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/cloudboss/unobin/pkg/sdk/cfg"
)

func isNonpersistentDataNode(dag *DAG, n *Node) bool {
	if n == nil || n.Category() != NodeDataSource {
		return false
	}
	return n.Nonpersistent || insideNonpersistentComposite(dag, n)
}

func insideNonpersistentComposite(dag *DAG, n *Node) bool {
	if dag == nil || n == nil {
		return false
	}
	for parent := n.Composite; parent != ""; {
		boundary := dag.Nodes[parent]
		if boundary == nil {
			return false
		}
		if boundary.Category() == NodeDataSource && boundary.Nonpersistent {
			return true
		}
		parent = boundary.Composite
	}
	return false
}

func nonpersistentLookupSet(dag *DAG) map[string]bool {
	if dag == nil {
		return nil
	}
	dag.nonpersistentOnce.Do(func() {
		var set map[string]bool
		for addr, node := range dag.Nodes {
			if !isNonpersistentDataNode(dag, node) {
				continue
			}
			if set == nil {
				set = map[string]bool{}
			}
			set[addr] = true
		}
		dag.nonpersistentLookups = set
	})
	return dag.nonpersistentLookups
}

func bindingLabel(n *Node) string {
	if n == nil {
		return ""
	}
	if n.LibraryPath != "" && n.Export() != "" {
		return n.LibraryPath + "." + n.Export()
	}
	if n.Alias != "" && n.Export() != "" {
		return n.Alias + "." + n.Export()
	}
	return n.Address
}

func rejectTemporaryValue(destination string, value *evaluatedValue) error {
	return checkNoTemporary(destination, nil, value)
}

func checkNoTemporary(destination string, path []string, value *evaluatedValue) error {
	if value == nil {
		return nil
	}
	if value.hasTemporaryOrigin() ||
		((value.kind == valuePending || value.pendingDomain) &&
			value.lifetimes&lifetimeTemporary != 0) {
		return temporaryDisallowedError(destination, path)
	}
	switch value.kind {
	case valueObject:
		for _, name := range sortedKeys(value.members) {
			if err := checkNoTemporary(
				destination, appendPathSegment(path, name), value.members[name],
			); err != nil {
				return err
			}
		}
	case valueList:
		for i, item := range value.elements {
			if err := checkNoTemporary(
				destination, appendPathSegment(path, fmt.Sprintf("[%d]", i)), item,
			); err != nil {
				return err
			}
		}
	}
	return nil
}

func temporaryDisallowedError(destination string, path []string) error {
	if len(path) == 0 {
		return fmt.Errorf("%s: nonpersistent data source values cannot be used here", destination)
	}
	return fmt.Errorf(
		"%s: field %q: nonpersistent data source values cannot be used here",
		destination, formatPolicyPath(path),
	)
}

func validateConfigurationNonpersistence(
	address string, lib *Library, value *evaluatedValue,
) error {
	if lib == nil || value == nil {
		return nil
	}
	allowed, err := libraryNonpersistentPaths(lib)
	if err != nil {
		return fmt.Errorf("%s: %w", address, err)
	}
	usedTemporary, err := checkConfigNonpersistence(address, allowed, nil, value)
	if err != nil {
		return err
	}
	if usedTemporary {
		if err := validateNonpersistentConfigurationAPI(lib); err != nil {
			return fmt.Errorf("%s: %w", address, err)
		}
	}
	return nil
}

func libraryNonpersistentPaths(lib *Library) ([]string, error) {
	if lib == nil {
		return nil, nil
	}
	var paths []string
	if lib.Schema != nil {
		paths = append(paths, lib.Schema.ConfigurationNonpersistentPaths...)
	}
	if lib.Configuration != nil {
		reflected, err := cfg.NonpersistentPaths(lib.Configuration.ValueType())
		if err != nil {
			return nil, err
		}
		paths = append(paths, reflected...)
	}
	slices.Sort(paths)
	return slices.Compact(paths), nil
}

func checkConfigNonpersistence(
	address string, allowed []string, path []string, value *evaluatedValue,
) (bool, error) {
	if value == nil {
		return false, nil
	}
	isTemporary := value.hasTemporaryOrigin() ||
		((value.kind == valuePending || value.pendingDomain) &&
			value.lifetimes&lifetimeTemporary != 0)
	if isTemporary {
		if len(path) == 0 || !nonpersistentPathAllowed(allowed, path) {
			return true, configTemporaryDisallowedError(address, path)
		}
		return true, nil
	}
	used := false
	switch value.kind {
	case valueObject:
		for _, name := range sortedKeys(value.members) {
			childUsed, err := checkConfigNonpersistence(
				address, allowed, appendPathSegment(path, name), value.members[name],
			)
			if err != nil {
				return true, err
			}
			used = used || childUsed
		}
	case valueList:
		for _, item := range value.elements {
			childUsed, err := checkConfigNonpersistence(
				address, allowed, appendPathSegment(path, "*"), item,
			)
			if err != nil {
				return true, err
			}
			used = used || childUsed
		}
	}
	return used, nil
}

func configTemporaryDisallowedError(address string, path []string) error {
	if len(path) == 0 {
		return fmt.Errorf(
			"%s: nonpersistent data source values are not allowed in top-level configuration",
			address,
		)
	}
	return fmt.Errorf(
		"%s: field %q: nonpersistent data source values require allow-nonpersistent",
		address, strings.Join(path, "."),
	)
}

func nonpersistentPathAllowed(allowed []string, path []string) bool {
	if len(path) == 0 {
		return false
	}
	for _, pattern := range allowed {
		parts := strings.Split(pattern, ".")
		if len(path) < len(parts) {
			continue
		}
		matched := true
		for i, part := range parts {
			if part != "*" && part != path[i] {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

func appendPathSegment(path []string, seg string) []string {
	out := make([]string, len(path)+1)
	copy(out, path)
	out[len(path)] = seg
	return out
}

func formatPolicyPath(path []string) string {
	var b strings.Builder
	for i, seg := range path {
		if strings.HasPrefix(seg, "[") {
			b.WriteString(seg)
			continue
		}
		if i > 0 {
			b.WriteByte('.')
		}
		b.WriteString(seg)
	}
	return b.String()
}

// publicDisplayMap builds a plan-safe display map and unresolved map from an
// evaluated object, omitting temporary values while keeping public siblings
// and pending display references.
func publicDisplayMap(value *evaluatedValue) (map[string]any, map[string][]string, error) {
	if value == nil || value.kind == valueNull {
		return nil, nil, nil
	}
	if value.kind != valueObject || value.pendingDomain || value.hasTemporaryOrigin() {
		return nil, nil, nil
	}
	out := make(map[string]any, len(value.members))
	var unresolved map[string][]string
	for _, name := range sortedKeys(value.members) {
		member := value.members[name]
		if member.hasPending() {
			if unresolved == nil {
				unresolved = map[string][]string{}
			}
			unresolved[name] = pendingDisplayReferences(member)
			rendered, err := publicDisplayValue(member)
			if err != nil {
				return nil, nil, err
			}
			out[name] = rendered
			continue
		}
		if member.hasTemporaryOrigin() {
			continue
		}
		rendered, err := publicDisplayValue(member)
		if err != nil {
			return nil, nil, err
		}
		out[name] = rendered
	}
	return out, unresolved, nil
}

func publicDisplayValue(value *evaluatedValue) (any, error) {
	if value == nil {
		return nil, nil
	}
	if value.kind == valuePending || value.pendingDomain {
		return PendingValue{Refs: pendingDisplayReferences(value)}, nil
	}
	if value.hasTemporaryOrigin() {
		return nil, nil
	}
	switch value.kind {
	case valueNull, valueAbsent:
		return nil, nil
	case valueScalar:
		if raw, ok := value.scalar.([]byte); ok {
			return slices.Clone(raw), nil
		}
		return value.scalar, nil
	case valueObject:
		out := make(map[string]any, len(value.members))
		for _, name := range sortedKeys(value.members) {
			child := value.members[name]
			if !child.hasPending() && child.hasTemporaryOrigin() {
				continue
			}
			rendered, err := publicDisplayValue(child)
			if err != nil {
				return nil, err
			}
			out[name] = rendered
		}
		return out, nil
	case valueList:
		out := make([]any, len(value.elements))
		for i, item := range value.elements {
			rendered, err := publicDisplayValue(item)
			if err != nil {
				return nil, err
			}
			out[i] = rendered
		}
		return out, nil
	default:
		return nil, fmt.Errorf("unsupported evaluated value kind")
	}
}

func mergeEvaluatedAttrs(inputs, outputs *evaluatedValue) *evaluatedValue {
	members := map[string]*evaluatedValue{}
	if inputs != nil && inputs.kind == valueObject {
		maps.Copy(members, inputs.members)
	}
	if outputs != nil && outputs.kind == valueObject {
		maps.Copy(members, outputs.members)
	}
	return objectEvaluatedValue(members)
}

func (e *Executor) compositeHasNodeDeps(boundary *Node) bool {
	if boundary == nil || e.DAG == nil {
		return false
	}
	sl := newScopeLocals(e.rootLocalExprs(), e.DAG.Nodes)
	refs := refsWithLocalsInScope(
		boundary.Body, sl.forScope(boundary.Composite), e.DAG.Nodes, boundary.Composite,
	)
	for _, ref := range refs {
		if _, ok := e.DAG.Nodes[ref]; ok {
			return true
		}
	}
	if boundary.ForEach != nil {
		forEachRefs := refsWithLocalsInScope(
			boundary.ForEach, sl.forScope(boundary.Composite), e.DAG.Nodes, boundary.Composite,
		)
		for _, ref := range forEachRefs {
			if _, ok := e.DAG.Nodes[ref]; ok {
				return true
			}
		}
	}
	return false
}
