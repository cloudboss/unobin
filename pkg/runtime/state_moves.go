package runtime

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/cloudboss/unobin/pkg/sdk/state"
)

type EntryMoveSpec struct {
	From EntryRef
	To   EntryRef
}

type EntryMoveMode int

const (
	EntryMoveStrict EntryMoveMode = iota
	EntryMoveIdempotent
)

type EntryMoveResult struct {
	From EntryRef
	To   EntryRef
}

type normalizedEntryMove struct {
	From   EntryRef
	To     EntryRef
	Prefix bool
}

func ApplyEntryMoves(
	snap *state.Snapshot,
	dag *DAG,
	libs map[string]*Library,
	specs []EntryMoveSpec,
	mode EntryMoveMode,
) (*state.Snapshot, []EntryMoveResult, error) {
	moves, err := normalizeEntryMoveSpecs(specs)
	if err != nil {
		return nil, nil, err
	}
	if snap == nil {
		if mode == EntryMoveStrict && len(moves) > 0 {
			return nil, nil, fmt.Errorf("state move: no current state")
		}
		return nil, nil, nil
	}
	if len(moves) == 0 {
		return cloneSnapshot(snap), nil, nil
	}

	stateRefs, err := entryMoveStateRefs(snap)
	if err != nil {
		return nil, nil, err
	}
	targetNodes := make(map[string]*Node, len(moves))
	for i := range moves {
		n, err := entryMoveTargetNode(dag, moves[i].To)
		if err != nil {
			return nil, nil, err
		}
		targetNodes[moves[i].To.String()] = n
	}
	for i := range moves {
		fromEntry := stateRefs[moves[i].From.String()]
		toNode := targetNodes[moves[i].To.String()]
		moves[i].Prefix = fromEntry != nil && fromEntry.Composite ||
			snap.FindScope(moves[i].From.Address) != nil
		moves[i].Prefix = moves[i].Prefix || toNode.IsComposite()
	}
	if mode == EntryMoveStrict {
		for _, move := range moves {
			if stateRefs[move.From.String()] == nil &&
				snap.FindScope(move.From.Address) == nil {
				return nil, nil, fmt.Errorf("no entry at %s", move.From.String())
			}
		}
	}

	changes, originals, err := entryMoveChanges(snap, moves)
	if err != nil {
		return nil, nil, err
	}
	prefixMoves := make(map[string]string)
	for _, move := range moves {
		if !move.Prefix {
			continue
		}
		if stateRefs[move.From.String()] != nil || hasMatchingScope(snap, move.From.Address) {
			prefixMoves[move.From.Address] = move.To.Address
		}
	}
	scopeChanges := scopeMoveChanges(snap, prefixMoves)
	if len(changes) == 0 && len(scopeChanges) == 0 {
		return cloneSnapshot(snap), nil, nil
	}
	if err := checkEntryMoveConflicts(snap, changes); err != nil {
		return nil, nil, err
	}
	if err := checkScopeMoveConflicts(snap, scopeChanges); err != nil {
		return nil, nil, err
	}
	if err := validateEntryMoveTargets(snap, dag, changes); err != nil {
		return nil, nil, err
	}
	if err := validateScopeMoves(snap, moves, targetNodes); err != nil {
		return nil, nil, err
	}

	out := cloneSnapshot(snap)
	results := make([]EntryMoveResult, 0, len(changes))
	exactMoves := make(map[string]string, len(changes))
	for idx, ent := range out.Entries {
		to, ok := changes[idx]
		if !ok {
			continue
		}
		if err := migrateMovedEntry(ent, dag, libs, to); err != nil {
			return nil, nil, err
		}
		exactMoves[originals[idx].Address] = to.Address
		ent.Address = to.Address
		results = append(results, EntryMoveResult{From: originals[idx], To: to})
	}
	for _, move := range moves {
		if !move.Prefix || snap.FindScope(move.From.Address) == nil {
			continue
		}
		if hasMovedEntryUnderPrefix(originals, move.From.Address) {
			continue
		}
		results = append(results, EntryMoveResult{From: move.From, To: move.To})
	}
	for _, ent := range out.Entries {
		ent.DependsOn = rewriteMovedDependsOn(ent.DependsOn, exactMoves, prefixMoves)
	}
	rewriteMovedScopes(out, prefixMoves)
	ensureMovedEntryScopes(out, dag, changes)
	if err := out.Validate(); err != nil {
		return nil, nil, err
	}
	return out, results, nil
}

func hasMatchingScope(snap *state.Snapshot, prefix string) bool {
	if snap == nil {
		return false
	}
	for _, sc := range snap.Scopes {
		if entryMoveHasAddressPrefix(sc.Address, prefix) {
			return true
		}
	}
	return false
}

func scopeMoveChanges(snap *state.Snapshot, prefixMoves map[string]string) map[int]string {
	if snap == nil || len(snap.Scopes) == 0 || len(prefixMoves) == 0 {
		return nil
	}
	out := map[int]string{}
	for i, sc := range snap.Scopes {
		if rewritten := rewriteMovedAddress(sc.Address, nil, prefixMoves); rewritten != sc.Address {
			out[i] = rewritten
		}
	}
	return out
}

func checkScopeMoveConflicts(snap *state.Snapshot, scopeChanges map[int]string) error {
	if len(scopeChanges) == 0 {
		return nil
	}
	occupied := make(map[string]bool, len(snap.Scopes))
	for i, sc := range snap.Scopes {
		if _, changed := scopeChanges[i]; changed {
			continue
		}
		occupied[sc.Address] = true
	}
	targets := make(map[string]bool, len(scopeChanges))
	for _, to := range scopeChanges {
		if occupied[to] || targets[to] {
			return fmt.Errorf("destination already exists at %s", to)
		}
		targets[to] = true
	}
	return nil
}

func hasMovedEntryUnderPrefix(originals map[int]EntryRef, prefix string) bool {
	for _, orig := range originals {
		if entryMoveHasAddressPrefix(orig.Address, prefix) {
			return true
		}
	}
	return false
}

func ensureMovedEntryScopes(out *state.Snapshot, dag *DAG, changes map[int]EntryRef) {
	if out == nil || dag == nil || len(changes) == 0 {
		return
	}
	for _, to := range changes {
		var ancestors []string
		for parent := DirectParent(to.Address); parent != ""; parent = DirectParent(parent) {
			ancestors = append(ancestors, parent)
		}
		for i := len(ancestors) - 1; i >= 0; i-- {
			scopeAddr := ancestors[i]
			if out.FindScope(scopeAddr) != nil {
				continue
			}
			if parentEntry := out.Find(scopeAddr); parentEntry != nil && parentEntry.Composite {
				continue
			}
			boundary := dag.Nodes[declarationAddress(scopeAddr)]
			if boundary == nil || !boundary.IsComposite() {
				continue
			}
			out.UpsertScope(&state.Scope{
				Address:  scopeAddr,
				Parent:   DirectParent(scopeAddr),
				Category: string(boundary.Category()),
				Binding:  bindingForNode(boundary),
			})
		}
	}
}

func validateScopeMoves(
	snap *state.Snapshot,
	moves []normalizedEntryMove,
	targetNodes map[string]*Node,
) error {
	for _, move := range moves {
		sc := snap.FindScope(move.From.Address)
		if sc == nil {
			continue
		}
		n := targetNodes[move.To.String()]
		if n == nil || !n.IsComposite() {
			return fmt.Errorf(
				"%s scope cannot move to non-composite %s", sc.Address, move.To.Address,
			)
		}
		if sc.Category != "" && Category(sc.Category) != n.Category() {
			return fmt.Errorf("%s scope cannot move to %s", sc.Category, n.Category())
		}
		if sc.Binding != nil &&
			(sc.Binding.LibraryPath != n.LibraryPath || sc.Binding.Export != n.Export()) {
			return fmt.Errorf(
				"%s cannot move to %s as kind %s differs from %s",
				sc.Address,
				n.Address,
				qualifiedMoveKind(sc.Binding.Alias, sc.Binding.Export),
				qualifiedMoveKind(n.Alias, n.Export()),
			)
		}
	}
	return nil
}

func rewriteMovedScopes(snap *state.Snapshot, prefixMoves map[string]string) {
	if snap == nil || len(snap.Scopes) == 0 || len(prefixMoves) == 0 {
		return
	}
	for _, sc := range snap.Scopes {
		sc.Address = rewriteMovedAddress(sc.Address, nil, prefixMoves)
		sc.Parent = DirectParent(sc.Address)
	}
	slices.SortFunc(snap.Scopes, func(a, b *state.Scope) int {
		return cmp.Compare(a.Address, b.Address)
	})
}

func normalizeEntryMoveSpecs(specs []EntryMoveSpec) ([]normalizedEntryMove, error) {
	edges := make(map[string]EntryRef, len(specs))
	order := make([]EntryRef, 0, len(specs))
	for _, spec := range specs {
		if SameEntryRef(spec.From, spec.To) {
			return nil, fmt.Errorf("state move %s: source and destination are the same", spec.From)
		}
		key := spec.From.String()
		if _, exists := edges[key]; exists {
			return nil, fmt.Errorf("duplicate source %s", key)
		}
		edges[key] = spec.To
		order = append(order, spec.From)
	}
	out := make([]normalizedEntryMove, 0, len(order))
	for _, from := range order {
		to, err := collapseEntryMove(from, edges)
		if err != nil {
			return nil, err
		}
		out = append(out, normalizedEntryMove{From: from, To: to})
	}
	return out, nil
}

func collapseEntryMove(from EntryRef, edges map[string]EntryRef) (EntryRef, error) {
	seen := map[string]int{}
	path := []string{}
	used := map[string]bool{}
	cur := from
	for {
		key := cur.String()
		if idx, ok := seen[key]; ok {
			cycle := append(path[idx:], key)
			return EntryRef{}, fmt.Errorf("cycle: %s", strings.Join(cycle, " -> "))
		}
		if next, ok := edges[key]; ok {
			seen[key] = len(path)
			path = append(path, key)
			used[key] = true
			cur = next
			continue
		}
		bestFrom := ""
		var bestTo EntryRef
		for src, dst := range edges {
			if src == key || !entryMoveHasAddressPrefix(cur.Address, src) {
				continue
			}
			if len(src) > len(bestFrom) {
				bestFrom = src
				bestTo = dst
			}
		}
		if bestFrom == "" {
			return cur, nil
		}
		if used[bestFrom] {
			return EntryRef{}, fmt.Errorf("cycle: %s -> %s", bestFrom, cur.Address)
		}
		seen[key] = len(path)
		path = append(path, key)
		used[bestFrom] = true
		cur = EntryRef{Address: bestTo.Address + cur.Address[len(bestFrom):]}
	}
}

func entryMoveStateRefs(snap *state.Snapshot) (map[string]*state.Entry, error) {
	refs := make(map[string]*state.Entry, len(snap.Entries))
	for i, ent := range snap.Entries {
		ref, ok := EntryRefFromEntry(ent)
		if !ok {
			return nil, fmt.Errorf("state entry %d is missing a valid state ref", i)
		}
		refs[ref.String()] = ent
	}
	return refs, nil
}

func entryMoveChanges(
	snap *state.Snapshot,
	moves []normalizedEntryMove,
) (map[int]EntryRef, map[int]EntryRef, error) {
	exact := make(map[string]normalizedEntryMove, len(moves))
	var prefixes []normalizedEntryMove
	for _, move := range moves {
		exact[move.From.String()] = move
		if move.Prefix {
			prefixes = append(prefixes, move)
		}
	}
	changes := map[int]EntryRef{}
	originals := map[int]EntryRef{}
	for i, ent := range snap.Entries {
		from, ok := EntryRefFromEntry(ent)
		if !ok {
			return nil, nil, fmt.Errorf("state entry %d is missing a valid state ref", i)
		}
		to, changed := entryMoveTargetForRef(from, exact, prefixes)
		if !changed || SameEntryRef(from, to) {
			continue
		}
		changes[i] = to
		originals[i] = from
	}
	return changes, originals, nil
}

func entryMoveTargetForRef(
	from EntryRef,
	exact map[string]normalizedEntryMove,
	prefixes []normalizedEntryMove,
) (EntryRef, bool) {
	cur := from
	changed := false
	used := map[string]bool{}
	for {
		if move, ok := exact[cur.String()]; ok {
			if used[move.From.String()] {
				break
			}
			used[move.From.String()] = true
			cur = move.To
			changed = true
			continue
		}
		best := normalizedEntryMove{}
		bestLen := -1
		for _, move := range prefixes {
			if !entryMoveHasAddressPrefix(cur.Address, move.From.Address) ||
				cur.Address == move.From.Address {
				continue
			}
			if len(move.From.Address) > bestLen {
				best = move
				bestLen = len(move.From.Address)
			}
		}
		if bestLen < 0 || used[best.From.String()] {
			break
		}
		used[best.From.String()] = true
		suffix := cur.Address[len(best.From.Address):]
		cur = EntryRef{Address: best.To.Address + suffix}
		changed = true
	}
	return cur, changed
}

func entryMoveHasAddressPrefix(address, prefix string) bool {
	return address == prefix || strings.HasPrefix(address, prefix+"/")
}

func rewriteMovedDependsOn(
	deps []string,
	exactMoves map[string]string,
	prefixMoves map[string]string,
) []string {
	if len(deps) == 0 || (len(exactMoves) == 0 && len(prefixMoves) == 0) {
		return deps
	}
	var out []string
	for i, dep := range deps {
		rewritten := rewriteMovedAddress(dep, exactMoves, prefixMoves)
		if out == nil && rewritten != dep {
			out = append([]string{}, deps[:i]...)
		}
		if out != nil {
			out = append(out, rewritten)
		}
	}
	if out == nil {
		return deps
	}
	return out
}

func rewriteMovedAddress(
	address string,
	exactMoves map[string]string,
	prefixMoves map[string]string,
) string {
	if exact, ok := exactMoves[address]; ok {
		return exact
	}
	bestFrom := ""
	bestTo := ""
	for from, to := range prefixMoves {
		if !entryMoveHasAddressPrefix(address, from) {
			continue
		}
		if len(from) > len(bestFrom) {
			bestFrom = from
			bestTo = to
		}
	}
	if bestFrom == "" {
		return address
	}
	return bestTo + address[len(bestFrom):]
}

func checkEntryMoveConflicts(snap *state.Snapshot, changes map[int]EntryRef) error {
	changed := make(map[int]bool, len(changes))
	for idx := range changes {
		changed[idx] = true
	}
	occupied := map[string]EntryRef{}
	for i, ent := range snap.Entries {
		if changed[i] {
			continue
		}
		ref, _ := EntryRefFromEntry(ent)
		occupied[ent.Address] = ref
	}
	targets := map[string]EntryRef{}
	for _, to := range changes {
		if ref, exists := occupied[to.Address]; exists {
			return fmt.Errorf("destination already exists at %s", ref.String())
		}
		if ref, exists := targets[to.Address]; exists {
			return fmt.Errorf("destination already exists at %s", ref.String())
		}
		targets[to.Address] = to
	}
	return nil
}

func validateEntryMoveTargets(
	snap *state.Snapshot,
	dag *DAG,
	changes map[int]EntryRef,
) error {
	for idx, to := range changes {
		n, err := entryMoveTargetNode(dag, to)
		if err != nil {
			return err
		}
		if err := validateEntryMoveTarget(snap.Entries[idx], n); err != nil {
			return err
		}
	}
	return nil
}

func entryMoveTargetNode(dag *DAG, ref EntryRef) (*Node, error) {
	if dag == nil {
		return nil, fmt.Errorf("state move %s: destination is not in this factory", ref.String())
	}
	n := dag.Nodes[declarationAddress(ref.Address)]
	if n == nil || !entryMoveNodeMatchesRef(n, ref) {
		return nil, fmt.Errorf("state move %s: destination is not in this factory", ref.String())
	}
	return n, nil
}

func entryMoveNodeMatchesRef(n *Node, ref EntryRef) bool {
	return n != nil && declarationAddress(ref.Address) == n.Address
}

func validateEntryMoveTarget(ent *state.Entry, n *Node) error {
	switch Category(ent.Category) {
	case NodeResource, NodeDataSource, NodeAction:
	default:
		return fmt.Errorf("unsupported state category %s", ent.Category)
	}
	if Category(ent.Category) != n.Category() {
		return fmt.Errorf("%s entry cannot move to %s", ent.Category, n.Category())
	}
	if ent.Composite != n.IsComposite() {
		return fmt.Errorf(
			"%s entry cannot move between primitive and composite declarations", ent.Category)
	}
	if ent.Binding == nil {
		return nil
	}
	if ent.Binding.LibraryPath != n.LibraryPath || ent.Binding.Export != n.Export() {
		return fmt.Errorf(
			"%s cannot move to %s as kind %s differs from %s",
			ent.Address,
			n.Address,
			qualifiedMoveKind(ent.Binding.Alias, ent.Binding.Export),
			qualifiedMoveKind(n.Alias, n.Export()),
		)
	}
	return nil
}

func qualifiedMoveKind(alias, kind string) string {
	if alias == "" {
		return kind
	}
	if kind == "" {
		return alias
	}
	return alias + "." + kind
}

func migrateMovedEntry(
	ent *state.Entry,
	dag *DAG,
	libs map[string]*Library,
	to EntryRef,
) error {
	if ent.Composite || ent.Category != string(NodeResource) {
		return nil
	}
	n, err := entryMoveTargetNode(dag, to)
	if err != nil {
		return err
	}
	lib, ok := librariesForNode(dag, libs, n)[n.Alias]
	if !ok {
		return fmt.Errorf("library %q is not imported", n.Alias)
	}
	rt, ok := lib.Resources[n.Export()]
	if !ok {
		return fmt.Errorf("library %s has no resource %q", n.Alias, n.Export())
	}
	migrated, err := migrateEntry(rt, n.Alias, ent.SchemaVersion,
		MigrationState{Inputs: ent.Inputs, Outputs: ent.Outputs})
	if err != nil {
		return err
	}
	ent.Inputs = migrated.Inputs
	ent.Outputs = migrated.Outputs
	ent.SchemaVersion = rt.SchemaVersion()
	return nil
}
