package runtime

import (
	"maps"
	"slices"

	"github.com/cloudboss/unobin/pkg/sdk/state"
)

// BuildPriorDependencyMap returns each snapshot entry's direct dependencies,
// including synthetic parent-to-child edges for composite entries.
func BuildPriorDependencyMap(snap *state.Snapshot) map[string][]string {
	if snap == nil {
		return nil
	}
	deps := make(map[string][]string, len(snap.Entries))
	for _, ent := range snap.Entries {
		if len(ent.DependsOn) > 0 {
			deps[ent.Address] = append(deps[ent.Address], ent.DependsOn...)
		}
		if parent := DirectParent(ent.Address); parent != "" &&
			(ent.Composite || ent.Category == string(NodeResource) ||
				ent.Category == string(NodeAction)) {
			deps[parent] = append(deps[parent], ent.Address)
		}
	}
	for addr, list := range deps {
		slices.Sort(list)
		deps[addr] = slices.Compact(list)
	}
	return deps
}

func deletionOrder(prior *state.Snapshot, destroying map[string]bool) map[string][]string {
	if prior == nil || len(destroying) == 0 {
		return nil
	}
	consumers := make(map[string][]string, len(prior.Entries))
	for addr, deps := range BuildPriorDependencyMap(prior) {
		for _, dep := range deps {
			consumers[dep] = append(consumers[dep], addr)
		}
	}
	resources := make(map[string]bool, len(prior.Entries))
	for _, entry := range prior.Entries {
		if !entry.Composite && entry.Category == string(NodeResource) {
			resources[entry.Address] = true
		}
	}

	// Start from each removal so a long chain of retained resources
	// needs only one walk per removed dependency.
	order := map[string][]string{}
	seen := map[string]string{}
	var stack []string
	for _, target := range slices.Sorted(maps.Keys(destroying)) {
		seen[target] = target
		stack = append(stack, consumers[target]...)
		for len(stack) > 0 {
			addr := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if seen[addr] == target {
				continue
			}
			seen[addr] = target
			if destroying[addr] || resources[addr] {
				order[addr] = append(order[addr], target)
			}
			if !destroying[addr] {
				stack = append(stack, consumers[addr]...)
			}
		}
	}
	return order
}

func collapseDependsOn(
	addr string, priorDeps map[string][]string, kept map[string]bool,
) []string {
	start := priorDeps[addr]
	if len(start) == 0 {
		return nil
	}
	seen := map[string]bool{addr: true}
	var out []string
	stack := append([]string(nil), start...)
	for len(stack) > 0 {
		p := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[p] {
			continue
		}
		seen[p] = true
		if kept[p] {
			out = append(out, p)
			continue
		}
		stack = append(stack, priorDeps[p]...)
	}
	if len(out) == 0 {
		return nil
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// CollapseSnapshotDependsOn rewrites each surviving entry's DependsOn slice so
// transitive edges through removed entries remain intact.
func CollapseSnapshotDependsOn(snap *state.Snapshot, priorDeps map[string][]string) {
	if snap == nil || len(snap.Entries) == 0 || len(priorDeps) == 0 {
		return
	}
	kept := make(map[string]bool, len(snap.Entries))
	for _, ent := range snap.Entries {
		kept[ent.Address] = true
	}
	for i, ent := range snap.Entries {
		deps := collapseDependsOn(ent.Address, priorDeps, kept)
		if !slices.Equal(ent.DependsOn, deps) {
			updated := *ent
			updated.DependsOn = deps
			snap.Entries[i] = &updated
		}
	}
}

func (e *Executor) applyRefreshPersistenceTransitions(rs, priorRS *runState) error {
	if rs == nil || rs.next == nil {
		return nil
	}
	if err := e.captureRefreshScopes(rs, priorRS); err != nil {
		return err
	}

	// Drop persisted data-source entries whose current declaration is nonpersistent.
	if e.DAG != nil {
		kept := rs.next.Entries[:0]
		for _, ent := range rs.next.Entries {
			node := e.DAG.Nodes[declarationAddress(ent.Address)]
			if isNonpersistentDataNode(e.DAG, node) {
				continue
			}
			kept = append(kept, ent)
		}
		rs.next.Entries = kept
	}

	priorDeps := BuildPriorDependencyMap(rs.prior)
	CollapseSnapshotDependsOn(rs.next, priorDeps)

	for _, ent := range rs.next.Entries {
		if err := e.scrubRefreshConfiguration(rs, priorRS, ent); err != nil {
			return err
		}
	}
	PruneUnusedScopes(rs.next)
	return nil
}

func (e *Executor) captureRefreshScopes(rs, priorRS *runState) error {
	if rs.prior == nil {
		return nil
	}
	if len(rs.prior.Scopes) > 0 {
		rs.next.Scopes = make([]*state.Scope, 0, len(rs.prior.Scopes))
		for _, sc := range rs.prior.Scopes {
			rs.next.Scopes = append(rs.next.Scopes, cloneScope(sc))
		}
	}
	for _, ent := range rs.prior.Entries {
		if !ent.Composite {
			continue
		}
		if err := e.ensureCapturedScope(rs, priorRS, ent.Address, ent); err != nil {
			return err
		}
	}
	for _, ent := range rs.next.Entries {
		for parent := DirectParent(ent.Address); parent != ""; parent = DirectParent(parent) {
			if rs.next.FindScope(parent) != nil {
				continue
			}
			priorEntry := rs.prior.Find(parent)
			if err := e.ensureCapturedScope(rs, priorRS, parent, priorEntry); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e *Executor) ensureCapturedScope(
	rs, priorRS *runState, addr string, priorEntry *state.Entry,
) error {
	existing := rs.next.FindScope(addr)
	var liveArgs *state.Projection
	if priorRS != nil {
		if scope := priorRS.composites[addr]; scope != nil && scope.inputValue != nil &&
			!scope.inputValue.hasPending() {
			proj, err := durableProjection(scope.inputValue)
			if err != nil {
				return err
			}
			liveArgs = &proj
		}
	}
	if existing != nil {
		if liveArgs != nil {
			existing.Arguments = liveArgs
		}
		return nil
	}

	var category string
	var binding *state.Binding
	var args *state.Projection
	if priorEntry != nil {
		category = priorEntry.Category
		binding = cloneBinding(priorEntry.Binding)
		if liveArgs != nil {
			args = liveArgs
		} else {
			proj, err := state.ProjectPublicMap(priorEntry.Inputs)
			if err != nil {
				return err
			}
			args = proj
		}
	} else if e.DAG != nil {
		if boundary := e.DAG.Nodes[declarationAddress(addr)]; boundary != nil &&
			boundary.IsComposite() {
			category = string(boundary.Category())
			binding = bindingForNode(boundary)
			args = liveArgs
		}
	}
	if category == "" || binding == nil {
		return nil
	}
	rs.next.Scopes = append(rs.next.Scopes, &state.Scope{
		Address:   addr,
		Parent:    DirectParent(addr),
		Category:  category,
		Binding:   binding,
		Arguments: args,
	})
	return nil
}

func (e *Executor) scrubRefreshConfiguration(
	rs, priorRS *runState, ent *state.Entry,
) error {
	if ent == nil || ent.Composite || ent.Configuration == nil {
		return nil
	}
	alias, _, ok := entryBindingParts(ent)
	if !ok {
		return nil
	}
	configAddr, _ := e.configurationAddress(ent.Address, alias)
	if priorRS != nil && priorRS.priorConfigProjections != nil {
		if liveProj := priorRS.priorConfigProjections[configAddr]; liveProj != nil {
			scrubbed := scrubProjectionFromLive(*ent.Configuration, *liveProj)
			ent.Configuration = &scrubbed
			return nil
		}
	}
	if rs.prior != nil && rs.prior.ImportedFormatVersion == state.LegacyFormatVersion {
		libs, err := e.priorLibrariesForAddress(rs, ent.Address)
		if err != nil {
			return err
		}
		lib := libs[alias]
		if lib != nil && ent.Binding != nil && lib.LibraryPath != ent.Binding.LibraryPath {
			lib = nil
		}
		allowed, err := libraryNonpersistentPaths(lib)
		if err != nil {
			return err
		}
		if len(allowed) > 0 {
			scrubbed := scrubLegacyAllowedPaths(*ent.Configuration, allowed, nil)
			ent.Configuration = &scrubbed
		}
	}
	return nil
}

func scrubProjectionFromLive(saved, live state.Projection) state.Projection {
	if live.Kind == state.ProjectionTemporary {
		return state.Projection{Kind: state.ProjectionTemporary}
	}
	if saved.Kind == state.ProjectionObject && live.Kind == state.ProjectionObject {
		members := make(map[string]state.Projection, len(saved.Members))
		maps.Copy(members, saved.Members)
		for k, liveChild := range live.Members {
			if savedChild, ok := saved.Members[k]; ok {
				members[k] = scrubProjectionFromLive(savedChild, liveChild)
			} else if liveChild.Kind == state.ProjectionTemporary {
				members[k] = state.Projection{Kind: state.ProjectionTemporary}
			}
		}
		return state.Projection{Kind: state.ProjectionObject, Members: members}
	}
	if saved.Kind == state.ProjectionList && live.Kind == state.ProjectionList {
		items := make([]state.Projection, len(saved.Items))
		if len(saved.Items) == len(live.Items) {
			for i := range saved.Items {
				items[i] = scrubProjectionFromLive(saved.Items[i], live.Items[i])
			}
		} else {
			for i := range saved.Items {
				item := *saved.Items[i].Clone()
				for _, liveItem := range live.Items {
					item = scrubProjectionFromLive(item, liveItem)
				}
				items[i] = item
			}
		}
		return state.Projection{Kind: state.ProjectionList, Items: items}
	}
	return *saved.Clone()
}

func scrubLegacyAllowedPaths(
	saved state.Projection, allowed []string, path []string,
) state.Projection {
	if len(path) > 0 && nonpersistentPathAllowed(allowed, path) {
		return state.Projection{Kind: state.ProjectionTemporary}
	}
	switch saved.Kind {
	case state.ProjectionObject:
		members := make(map[string]state.Projection, len(saved.Members))
		for k, child := range saved.Members {
			members[k] = scrubLegacyAllowedPaths(child, allowed, appendPathSegment(path, k))
		}
		return state.Projection{Kind: state.ProjectionObject, Members: members}
	case state.ProjectionList:
		items := make([]state.Projection, len(saved.Items))
		for i, child := range saved.Items {
			items[i] = scrubLegacyAllowedPaths(child, allowed, appendPathSegment(path, "*"))
		}
		return state.Projection{Kind: state.ProjectionList, Items: items}
	default:
		return *saved.Clone()
	}
}
