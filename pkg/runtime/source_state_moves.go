package runtime

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/cloudboss/unobin/pkg/diagnostic"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

func syntaxEntryMoveSpecs(decls []syntax.StateMoveDecl) ([]EntryMoveSpec, error) {
	specs := make([]EntryMoveSpec, 0, len(decls))
	for i, decl := range decls {
		if decl.From == nil || decl.To == nil {
			continue
		}
		from := decl.From.Ref
		if from.Address == "" {
			return nil, fmt.Errorf("state-moves[%d].from: expected state ref", i)
		}
		to := decl.To.Ref
		if to.Address == "" {
			return nil, fmt.Errorf("state-moves[%d].to: expected state ref", i)
		}
		specs = append(specs, EntryMoveSpec{From: from, To: to})
	}
	return specs, nil
}

func (e *Executor) rootEntryMoveSpecs() ([]EntryMoveSpec, error) {
	if e.SyntaxSource == nil {
		return nil, nil
	}
	return syntaxEntryMoveSpecs(e.SyntaxSource.StateMoves)
}

func (e *Executor) applySourceEntryMoves(rs *runState) ([]PlannedEntryMove, error) {
	specs, err := e.sourceEntryMoveSpecs(rs.prior)
	if err != nil {
		return nil, err
	}
	if len(specs) == 0 {
		return nil, nil
	}
	next, results, err := ApplyEntryMoves(
		rs.prior,
		e.DAG,
		e.Libraries,
		specs,
		EntryMoveIdempotent,
	)
	if err != nil {
		return nil, err
	}
	if next != nil {
		rs.prior = next
		rs.priorEntries = indexSnapshotEntries(next)
	}
	planned := make([]PlannedEntryMove, 0, len(results))
	for _, result := range results {
		planned = append(planned, PlannedEntryMove{
			From: result.From.String(),
			To:   result.To.String(),
		})
	}
	return planned, nil
}

func (e *Executor) sourceEntryMoveSpecs(prior *state.Snapshot) ([]EntryMoveSpec, error) {
	root, err := e.rootEntryMoveSpecs()
	if err != nil {
		return nil, err
	}
	composite, err := e.compositeEntryMoveSpecs(prior, root)
	if err != nil {
		return nil, err
	}
	return append(root, composite...), nil
}

func (e *Executor) compositeEntryMoveSpecs(
	prior *state.Snapshot,
	root []EntryMoveSpec,
) ([]EntryMoveSpec, error) {
	if prior == nil || e.DAG == nil {
		return nil, nil
	}
	var specs []EntryMoveSpec
	known := append([]EntryMoveSpec(nil), root...)
	nodes := make([]*Node, 0, len(e.DAG.Nodes))
	for _, n := range e.DAG.Nodes {
		if n.IsComposite() && len(n.CompositeSyntaxBody.StateMoves) > 0 {
			nodes = append(nodes, n)
		}
	}
	slices.SortFunc(nodes, func(a, b *Node) int {
		return cmp.Compare(a.Address, b.Address)
	})
	for _, n := range nodes {
		relative, err := syntaxEntryMoveSpecs(n.CompositeSyntaxBody.StateMoves)
		if err != nil {
			return nil, err
		}
		prefixes, err := e.compositeEntryMovePrefixes(prior, n, known)
		if err != nil {
			return nil, err
		}
		for _, prefix := range prefixes {
			for _, spec := range relative {
				expanded := EntryMoveSpec{
					From: prefixedEntryRef(prefix.from, spec.From),
					To:   prefixedEntryRef(prefix.to, spec.To),
				}
				specs = append(specs, expanded)
				known = append(known, expanded)
			}
		}
	}
	return specs, nil
}

type compositeEntryMovePrefix struct {
	from string
	to   string
}

func (e *Executor) compositeEntryMovePrefixes(
	prior *state.Snapshot,
	n *Node,
	specs []EntryMoveSpec,
) ([]compositeEntryMovePrefix, error) {
	var prefixes []compositeEntryMovePrefix
	seen := map[compositeEntryMovePrefix]bool{}
	byFrom := map[string]int{}
	add := func(prefix compositeEntryMovePrefix) {
		if idx, ok := byFrom[prefix.from]; ok {
			current := prefixes[idx]
			if current.to == prefix.to {
				return
			}
			if current.to == current.from && prefix.to != prefix.from {
				delete(seen, current)
				seen[prefix] = true
				prefixes[idx] = prefix
				return
			}
			if current.to != current.from && prefix.to == prefix.from {
				return
			}
		}
		if !seen[prefix] {
			seen[prefix] = true
			byFrom[prefix.from] = len(prefixes)
			prefixes = append(prefixes, prefix)
		}
	}
	binding := bindingForNode(n)
	for _, ent := range prior.Entries {
		if !ent.Composite {
			continue
		}
		if declarationAddress(ent.Address) != n.Address ||
			!sameBindingTarget(ent.Binding, binding) {
			continue
		}
		add(compositeEntryMovePrefix{from: ent.Address, to: ent.Address})
	}
	for _, sc := range prior.Scopes {
		if declarationAddress(sc.Address) != n.Address ||
			!sameBindingTarget(sc.Binding, binding) {
			continue
		}
		add(compositeEntryMovePrefix{from: sc.Address, to: sc.Address})
	}
	moves, err := normalizeEntryMoveSpecs(specs)
	if err != nil {
		return nil, err
	}
	for _, spec := range moves {
		toTemplate := declarationAddress(spec.To.Address)
		if toTemplate == n.Address {
			add(compositeEntryMovePrefix{from: spec.From.Address, to: spec.To.Address})
			continue
		}
		if !entryMoveHasAddressPrefix(n.Address, toTemplate) || n.Address == toTemplate {
			continue
		}
		toNode, err := EntryMoveTargetNode(e.DAG, spec.To)
		if err != nil {
			return nil, err
		}
		if !toNode.IsComposite() {
			continue
		}
		suffix := n.Address[len(toTemplate):]
		fromAddress := spec.From.Address + suffix
		if !priorCompositeEntryHasBinding(prior, fromAddress, binding) {
			continue
		}
		add(compositeEntryMovePrefix{from: fromAddress, to: spec.To.Address + suffix})
	}
	slices.SortFunc(prefixes, func(a, b compositeEntryMovePrefix) int {
		return cmp.Or(cmp.Compare(a.from, b.from), cmp.Compare(a.to, b.to))
	})
	return prefixes, nil
}

func priorCompositeEntryHasBinding(
	prior *state.Snapshot,
	address string,
	binding *state.Binding,
) bool {
	for _, ent := range prior.Entries {
		if !ent.Composite {
			continue
		}
		if ent.Address == address && sameBindingTarget(ent.Binding, binding) {
			return true
		}
	}
	for _, sc := range prior.Scopes {
		if sc.Address == address && sameBindingTarget(sc.Binding, binding) {
			return true
		}
	}
	return false
}

func sameBindingTarget(a, b *state.Binding) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	if a.LibraryPath != "" && b.LibraryPath != "" {
		return a.LibraryPath == b.LibraryPath && a.Export == b.Export
	}
	return sameBinding(a, b)
}

func prefixedEntryRef(prefix string, ref EntryRef) EntryRef {
	return EntryRef{Address: joinAddress(prefix, ref.Address)}
}

func (e *Executor) applyPlannedEntryMoves(rs *runState, moves []PlannedEntryMove) error {
	if len(moves) == 0 {
		return nil
	}
	specs := make([]EntryMoveSpec, 0, len(moves))
	for i, move := range moves {
		from, err := ParseEntryRef(move.From)
		if err != nil {
			return diagnostic.Context(fmt.Sprintf("state-moves[%d].from", i), err)
		}
		to, err := ParseEntryRef(move.To)
		if err != nil {
			return diagnostic.Context(fmt.Sprintf("state-moves[%d].to", i), err)
		}
		specs = append(specs, EntryMoveSpec{From: from, To: to})
	}
	next, _, err := ApplyEntryMoves(
		rs.next,
		e.DAG,
		e.Libraries,
		specs,
		EntryMoveStrict,
	)
	if err != nil {
		return err
	}
	if next != nil {
		rs.next = next
		rs.prior = cloneSnapshot(next)
		rs.priorEntries = indexSnapshotEntries(rs.prior)
	}
	return nil
}
