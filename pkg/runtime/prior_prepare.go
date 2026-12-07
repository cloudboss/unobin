package runtime

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/cloudboss/unobin/pkg/diagnostic"
	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

const missingTemporaryInputView = "missing-temporary-input"

func evaluatedValueFromProjection(
	scopeAddr string, path []string, proj *state.Projection,
) (*evaluatedValue, error) {
	if proj == nil {
		return &evaluatedValue{kind: valueNull, lifetimes: lifetimePublic}, nil
	}
	switch proj.Kind {
	case state.ProjectionKnown:
		return newEvaluatedValue(proj.Value)
	case state.ProjectionAbsent:
		return &evaluatedValue{kind: valueAbsent, lifetimes: lifetimePublic}, nil
	case state.ProjectionTemporary:
		fieldPath := formatPolicyPath(path)
		pending := pendingEvaluatedValue(
			[]valuePrerequisite{{
				address: scopeAddr + "#" + fieldPath,
				view:    missingTemporaryInputView,
			}},
			nil,
			lifetimeTemporary,
		)
		pending.displayRefs = []string{"input." + fieldPath}
		return pending, nil
	case state.ProjectionObject:
		members := make(map[string]*evaluatedValue, len(proj.Members))
		for _, name := range sortedKeys(proj.Members) {
			child := proj.Members[name]
			val, err := evaluatedValueFromProjection(
				scopeAddr, appendPathSegment(path, name), &child,
			)
			if err != nil {
				return nil, err
			}
			members[name] = val
		}
		return objectEvaluatedValue(members), nil
	case state.ProjectionList:
		elements := make([]*evaluatedValue, len(proj.Items))
		for i := range proj.Items {
			val, err := evaluatedValueFromProjection(
				scopeAddr, appendPathSegment(path, fmt.Sprintf("[%d]", i)), &proj.Items[i],
			)
			if err != nil {
				return nil, err
			}
			elements[i] = val
		}
		return listEvaluatedValue(elements), nil
	case state.ProjectionPending:
		return nil, fmt.Errorf("scope %s: saved arguments cannot contain pending values", scopeAddr)
	default:
		return nil, fmt.Errorf("scope %s: unsupported projection kind %q", scopeAddr, proj.Kind)
	}
}

func findMissingTemporaryInput(value *evaluatedValue) (scopeAddr, inputPath string, ok bool) {
	if value == nil {
		return "", "", false
	}
	for _, prereq := range value.pendingPrereqs {
		if prereq.view == missingTemporaryInputView {
			if s, field, found := strings.Cut(prereq.address, "#"); found {
				return s, field, true
			}
		}
	}
	for _, prereq := range value.evalPrereqs {
		if prereq.view == missingTemporaryInputView {
			if s, field, found := strings.Cut(prereq.address, "#"); found {
				return s, field, true
			}
		}
	}
	switch value.kind {
	case valueObject:
		for _, name := range sortedKeys(value.members) {
			if s, field, found := findMissingTemporaryInput(value.members[name]); found {
				return s, field, true
			}
		}
	case valueList:
		for _, item := range value.elements {
			if s, field, found := findMissingTemporaryInput(item); found {
				return s, field, true
			}
		}
	}
	return "", "", false
}

func missingTemporaryInputError(configAddr, scopeAddr, inputPath string) error {
	return fmt.Errorf(
		"cannot evaluate %s: removed composite %s is missing nonpersistent caller input %q",
		configAddr, scopeAddr, inputPath,
	)
}

func (e *Executor) preparePriorConfigurations(
	ctx context.Context,
	run *runState,
	prior *state.Snapshot,
	inputs map[string]any,
	evalLookups bool,
	requiredResources []*state.Entry,
) (*runState, error) {
	if prior == nil || e.DAG == nil {
		return nil, nil
	}
	priorRS, err := e.newStateScopes(run.operation, prior, inputs)
	if err != nil {
		return nil, err
	}
	priorRS.preparedScopes = map[string]bool{}
	priorRS.priorConfigProjections = map[string]*state.Projection{}
	priorRS.configErrors = map[string]error{}

	owners := map[string]bool{"": true}
	for _, entry := range prior.Entries {
		if entry.Composite || entry.Category != string(NodeResource) {
			continue
		}
		for parent := DirectParent(entry.Address); parent != ""; parent = DirectParent(parent) {
			owners[parent] = true
		}
	}

	sortedOwners := slices.SortedFunc(maps.Keys(owners), compareScopeDepth)
	for _, owner := range sortedOwners {
		if priorRS.preparedScopes[owner] {
			continue
		}
		scope := priorRS.eval
		var boundary *Node
		scopeNonpersistent := false
		if owner != "" {
			scope, err = e.ensureCompositeScope(priorRS, owner)
			if err != nil {
				return nil, err
			}
			parent, err := e.enclosingScope(priorRS, owner)
			if err != nil {
				return nil, err
			}
			boundary, err = e.scopeBoundary(priorRS, owner, parent)
			if err != nil {
				return nil, err
			}
			scopeNonpersistent = e.isPriorScopeNonpersistent(priorRS, owner, boundary)
		}
		if err := e.preparePriorScope(
			ctx, priorRS, owner, boundary, scope, owners, evalLookups, scopeNonpersistent, false,
		); err != nil {
			return nil, err
		}
	}

	for _, ent := range requiredResources {
		if ent == nil || ent.Composite || ent.Category != string(NodeResource) {
			continue
		}
		alias, _, ok := entryBindingParts(ent)
		if !ok {
			continue
		}
		configAddr, _ := e.configurationAddress(ent.Address, alias)
		if cfgErr := priorRS.configErrors[configAddr]; cfgErr != nil {
			return nil, fmt.Errorf("%s: %w", ent.Address, cfgErr)
		}
	}
	return priorRS, nil
}

func compareScopeDepth(a, b string) int {
	da := strings.Count(a, "/")
	db := strings.Count(b, "/")
	if a == "" {
		da = -1
	}
	if b == "" {
		db = -1
	}
	if da != db {
		return cmp.Compare(da, db)
	}
	return cmp.Compare(a, b)
}

func (e *Executor) isPriorScopeNonpersistent(
	priorRS *runState, owner string, boundary *Node,
) bool {
	if boundary == nil {
		return false
	}
	if e.DAG != nil {
		if dagNode := e.DAG.Nodes[declarationAddress(owner)]; dagNode != nil {
			return isNonpersistentDataNode(e.DAG, dagNode)
		}
	}
	if boundary.Category() == NodeDataSource &&
		(boundary.Nonpersistent || priorRS.scopeSnapshot.find(owner) == nil) {
		return true
	}
	for parent := DirectParent(owner); parent != ""; parent = DirectParent(parent) {
		if e.DAG != nil {
			if dagNode := e.DAG.Nodes[declarationAddress(parent)]; dagNode != nil &&
				isNonpersistentDataNode(e.DAG, dagNode) {
				return true
			}
		}
		if sc := priorRS.scopeSnapshot.snapshot.FindScope(parent); sc != nil &&
			sc.Category == string(NodeDataSource) && priorRS.scopeSnapshot.find(parent) == nil {
			return true
		}
	}
	return false
}

func (e *Executor) preparePriorScope(
	ctx context.Context,
	priorRS *runState,
	owner string,
	boundary *Node,
	scope *EvalContext,
	owners map[string]bool,
	evalLookups bool,
	scopeNonpersistent bool,
	needOutputs bool,
) error {
	if priorRS.preparedScopes[owner] {
		return nil
	}
	priorRS.preparedScopes[owner] = true
	priorRS.operation.storePriorScopeLibraries(owner, scope.Libraries)

	configNodes := e.scopeConfigurationNodes(owner, boundary)
	var dataNodes []*Node
	if evalLookups {
		candidates := e.scopePriorCandidateDataNodes(
			priorRS, owner, boundary, scope, scopeNonpersistent,
		)
		dataNodes = e.filterNeededPriorDataNodes(
			owner, boundary, owners, candidates, configNodes, needOutputs,
		)
	}
	if len(dataNodes) == 0 {
		for _, node := range configNodes {
			if err := e.seedPriorConfigNode(priorRS, node, scope); err != nil {
				return err
			}
		}
		return nil
	}

	ordered, err := orderPriorScopeNodes(owner, boundary, e.rootLocalExprs(), dataNodes, configNodes)
	if err != nil {
		return err
	}
	for _, node := range ordered {
		switch node.Category() {
		case NodeLibraryConfig:
			if err := e.seedPriorConfigNode(priorRS, node, scope); err != nil {
				return err
			}
		case NodeDataSource:
			if err := e.preparePriorDataNode(
				ctx, priorRS, node, scope, owners, evalLookups,
			); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e *Executor) scopePriorCandidateDataNodes(
	priorRS *runState,
	owner string,
	boundary *Node,
	scope *EvalContext,
	scopeNonpersistent bool,
) []*Node {
	var out []*Node
	if owner == "" {
		if e.DAG == nil {
			return nil
		}
		for _, addr := range slices.Sorted(maps.Keys(e.DAG.Nodes)) {
			node := e.DAG.Nodes[addr]
			if node.Composite != "" || node.Category() != NodeDataSource {
				continue
			}
			nonpersistent := isNonpersistentDataNode(e.DAG, node)
			if !nonpersistent && priorRS.scopeSnapshot.find(addr) != nil {
				continue
			}
			out = append(out, node)
		}
		return out
	}
	if boundary == nil || boundary.CompositeSyntaxBody == nil {
		return nil
	}
	for _, decl := range boundary.CompositeSyntaxBody.Data {
		addr := composeNameAddress(owner, NodeDataSource, decl.Name.Name)
		var dagNode *Node
		if e.DAG != nil {
			dagNode = e.DAG.Nodes[declarationAddress(addr)]
		}
		nonpersistent := scopeNonpersistent || extractNonpersistent(decl.Body)
		if dagNode != nil {
			nonpersistent = nonpersistent || isNonpersistentDataNode(e.DAG, dagNode)
		}
		if !nonpersistent && priorRS.scopeSnapshot.find(addr) != nil {
			continue
		}
		if dagNode != nil {
			cloned := *dagNode
			cloned.Address = addr
			cloned.Composite = owner
			cloned.Nonpersistent = nonpersistent
			out = append(out, &cloned)
			continue
		}
		node := directPriorDataNode(owner, decl, scope.Libraries)
		node.Nonpersistent = nonpersistent
		out = append(out, node)
	}
	return out
}

func (e *Executor) filterNeededPriorDataNodes(
	owner string,
	boundary *Node,
	owners map[string]bool,
	candidates []*Node,
	configNodes []*Node,
	needOutputs bool,
) []*Node {
	if len(candidates) == 0 {
		return nil
	}
	byAddr := make(map[string]*Node, len(candidates)+len(configNodes))
	for _, n := range candidates {
		byAddr[n.Address] = n
	}
	for _, n := range configNodes {
		byAddr[n.Address] = n
	}
	locals := e.rootLocalExprs()
	if boundary != nil {
		locals = compositeLocalExprs(boundary)
	}

	needed := map[string]bool{}
	var queue []string
	markRef := func(ref string) {
		node, ok := byAddr[ref]
		if !ok || needed[ref] {
			return
		}
		needed[ref] = true
		if node.Category() == NodeDataSource || node.Category() == NodeLibraryConfig {
			queue = append(queue, ref)
		}
	}

	for _, cfgNode := range configNodes {
		for _, ref := range bodyDeps(cfgNode.Body, locals, byAddr, owner) {
			markRef(ref)
		}
	}
	if needOutputs && boundary != nil && boundary.CompositeSyntaxBody != nil {
		for _, out := range boundary.CompositeSyntaxBody.Outputs {
			for _, ref := range refsWithLocalsInScope(out.Body, locals, byAddr, owner) {
				markRef(ref)
			}
		}
	}
	for childOwner := range owners {
		if DirectParent(childOwner) != owner || e.DAG == nil {
			continue
		}
		childBoundary := e.DAG.Nodes[declarationAddress(childOwner)]
		if childBoundary == nil || childBoundary.Body == nil {
			continue
		}
		for _, ref := range refsWithLocalsInScope(childBoundary.Body, locals, byAddr, owner) {
			markRef(ref)
		}
		if childBoundary.ForEach != nil {
			for _, ref := range refsWithLocalsInScope(
				childBoundary.ForEach, locals, byAddr, owner,
			) {
				markRef(ref)
			}
		}
	}

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		node := byAddr[cur]
		for _, ref := range bodyDeps(node.Body, locals, byAddr, owner) {
			markRef(ref)
		}
		if node.ForEach != nil {
			for _, ref := range refsWithLocalsInScope(node.ForEach, locals, byAddr, owner) {
				markRef(ref)
			}
		}
		if node.Category() == NodeDataSource && !node.IsComposite() {
			if cfgAddr, ok := libraryConfigNode(byAddr, owner, node.Alias); ok {
				markRef(cfgAddr)
			}
		}
	}

	var out []*Node
	for _, n := range candidates {
		if needed[n.Address] {
			out = append(out, n)
		}
	}
	return out
}

func directPriorDataNode(
	owner string, decl syntax.NodeDecl, libs map[string]*Library,
) *Node {
	alias := decl.Selector.Alias.Name
	export := decl.Selector.Export.Name
	name := decl.Name.Name
	addr := composeNameAddress(owner, NodeDataSource, name)
	node := &Node{
		Address:       addr,
		Kind:          NodeDataSource,
		Alias:         alias,
		LibraryPath:   libraryPathForAlias(libs, alias),
		Type:          export,
		Name:          name,
		Body:          decl.Body,
		Composite:     owner,
		ForEach:       extractForEach(decl.Body),
		Nonpersistent: true,
	}
	if composite := lookupComposite(libs, alias, NodeDataSource, export); composite != nil {
		node.CompositeSyntaxBody = composite.SyntaxBody
		node.AssetSetID = composite.AssetSetID
		node.Libraries = composite.Libraries
		node.LibraryConfigSchemas = composite.LibraryConfigSchemas
	}
	return node
}

func orderPriorScopeNodes(
	owner string,
	boundary *Node,
	rootLocals map[string]lang.Expr,
	dataNodes []*Node,
	configNodes []*Node,
) ([]*Node, error) {
	byAddr := make(map[string]*Node, len(dataNodes)+len(configNodes))
	for _, n := range dataNodes {
		byAddr[n.Address] = n
	}
	for _, n := range configNodes {
		byAddr[n.Address] = n
	}
	locals := rootLocals
	if boundary != nil {
		locals = compositeLocalExprs(boundary)
	}

	indegree := make(map[string]int, len(byAddr))
	dependents := make(map[string][]string, len(byAddr))
	for addr := range byAddr {
		indegree[addr] = 0
	}
	for addr, node := range byAddr {
		seen := map[string]bool{}
		addDep := func(dep string) {
			if dep == addr || seen[dep] {
				return
			}
			if _, ok := byAddr[dep]; !ok {
				return
			}
			seen[dep] = true
			dependents[dep] = append(dependents[dep], addr)
			indegree[addr]++
		}
		for _, ref := range bodyDeps(node.Body, locals, byAddr, owner) {
			addDep(ref)
		}
		if node.ForEach != nil {
			for _, ref := range refsWithLocalsInScope(node.ForEach, locals, byAddr, owner) {
				addDep(ref)
			}
		}
		if node.Category() == NodeDataSource && !node.IsComposite() {
			if cfgAddr, ok := libraryConfigNode(byAddr, owner, node.Alias); ok {
				addDep(cfgAddr)
			}
		}
	}

	var ready []string
	for addr, deg := range indegree {
		if deg == 0 {
			ready = append(ready, addr)
		}
	}
	slices.Sort(ready)

	ordered := make([]*Node, 0, len(byAddr))
	for len(ready) > 0 {
		addr := ready[0]
		ready = ready[1:]
		ordered = append(ordered, byAddr[addr])
		for _, dep := range dependents[addr] {
			indegree[dep]--
			if indegree[dep] == 0 {
				ready = append(ready, dep)
				slices.Sort(ready)
			}
		}
	}
	if len(ordered) != len(byAddr) {
		var stuck []string
		for addr, deg := range indegree {
			if deg > 0 {
				stuck = append(stuck, addr)
			}
		}
		slices.Sort(stuck)
		return nil, fmt.Errorf("cycle detected among: %v", stuck)
	}
	return ordered, nil
}

func (e *Executor) preparePriorDataNode(
	ctx context.Context,
	priorRS *runState,
	node *Node,
	scope *EvalContext,
	owners map[string]bool,
	evalLookups bool,
) error {
	if node.ForEach != nil {
		instances, err := forEachInstancesFor(priorRS, node.Address, node.ForEach, scope)
		if err != nil {
			if errors.Is(err, ErrEvalNotFound) {
				return nil
			}
			return diagnostic.Context(node.Address, err)
		}
		for _, key := range sortedKeys(instances) {
			instAddr := instanceAddress(node.Address, key)
			instScope := childScopeWithEach(scope, key, instances[key])
			if err := e.preparePriorDataInstance(
				ctx, priorRS, node, instAddr, key, scope, instScope, owners, evalLookups,
			); err != nil {
				return err
			}
		}
		return nil
	}
	return e.preparePriorDataInstance(
		ctx, priorRS, node, node.Address, "", scope, scope, owners, evalLookups,
	)
}

func (e *Executor) preparePriorDataInstance(
	ctx context.Context,
	priorRS *runState,
	node *Node,
	instAddr string,
	instKey string,
	parentScope *EvalContext,
	bodyScope *EvalContext,
	owners map[string]bool,
	evalLookups bool,
) error {
	if node.IsComposite() {
		return e.preparePriorCompositeDataInstance(
			ctx, priorRS, node, instAddr, instKey, parentScope, owners, evalLookups,
		)
	}
	bodyVal, err := evaluateBody(node.Body, bodyScope)
	if err != nil {
		return diagnostic.Context(instAddr, err)
	}
	if scopeAddr, inputPath, missing := findMissingTemporaryInput(bodyVal); missing {
		pending := pendingEvaluatedValue(
			[]valuePrerequisite{{
				address: scopeAddr + "#" + inputPath,
				view:    missingTemporaryInputView,
			}},
			nil,
			lifetimeTemporary,
		)
		return seedScopeValue(parentScope, NodeDataSource, node.Address, instKey, pending)
	}
	if bodyVal.hasPending() || len(valueEvalPrereqs(bodyVal)) > 0 {
		return nil
	}
	inputs, err := bodyVal.ordinaryMap()
	if err != nil {
		if errors.Is(err, ErrEvalNotFound) {
			return nil
		}
		return diagnostic.Context(instAddr, err)
	}
	lib, ok := parentScope.Libraries[node.Alias]
	if !ok {
		return fmt.Errorf("%s: library %q is not imported", instAddr, node.Alias)
	}
	if err := prepareDesiredInputsForLibrary(node, lib, inputs, nil); err != nil {
		return diagnostic.Context(instAddr, err)
	}
	dt, ok := lib.DataSources[node.Export()]
	if !ok {
		return fmt.Errorf("%s: library %s has no data-source %q",
			instAddr, node.Alias, node.Export())
	}
	receiver, err := newReceiverGuarded(dt)
	if err != nil {
		return diagnostic.Context(instAddr, err)
	}
	if err := e.decodeInputs(receiver, inputs); err != nil {
		return diagnostic.Context(instAddr, err)
	}
	cfgVal, err := e.configForStateAddress(priorRS, instAddr, node.Alias)
	if err != nil {
		// Config inside the same scope may itself be waiting on a missing caller input.
		configAddr, _ := e.configurationAddress(instAddr, node.Alias)
		if cfgErr := priorRS.configErrors[configAddr]; cfgErr != nil {
			return diagnostic.Context(instAddr, cfgErr)
		}
		return diagnostic.Context(instAddr, err)
	}
	key := acquisitionKey{address: instAddr, binding: bindingLabel(node), generation: 0}
	outVal, err := priorRS.operation.acquire(
		ctx, key, func(acqCtx context.Context) (*evaluatedValue, error) {
			result, err := dt.Read(acqCtx, receiver, cfgVal)
			if err != nil {
				blameLibrary(err, node.Alias)
				return nil, diagnostic.Context("read", err)
			}
			outputs, err := mapify(result)
			if err != nil {
				return nil, fmt.Errorf("convert outputs: %w", err)
			}
			return newEvaluatedValue(outputs)
		},
	)
	if err != nil {
		return diagnostic.Context(instAddr, err)
	}
	attrs := mergeEvaluatedAttrs(bodyVal, outVal)
	if node.Nonpersistent {
		origin := lookupOrigin{address: instAddr, binding: bindingLabel(node), generation: 0}
		attrs = attrs.withOrigins(origin)
	}
	return seedScopeValue(parentScope, NodeDataSource, node.Address, instKey, attrs)
}

func (e *Executor) preparePriorCompositeDataInstance(
	ctx context.Context,
	priorRS *runState,
	node *Node,
	instAddr string,
	instKey string,
	parentScope *EvalContext,
	owners map[string]bool,
	evalLookups bool,
) error {
	childScope, err := e.ensureCompositeScope(priorRS, instAddr)
	if err != nil {
		return err
	}
	childBoundary, err := e.scopeBoundary(priorRS, instAddr, parentScope)
	if err != nil {
		return err
	}
	if err := e.preparePriorScope(
		ctx, priorRS, instAddr, childBoundary, childScope, owners, evalLookups,
		node.Nonpersistent, true,
	); err != nil {
		return err
	}
	if childBoundary.CompositeSyntaxBody == nil {
		return nil
	}
	outputsVal, err := evaluateCompositeOutputDecls(compositeOutputs(childBoundary), childScope)
	if err != nil {
		return diagnostic.Context(instAddr, err)
	}
	if outputsVal == nil {
		outputsVal = objectEvaluatedValue(nil)
	}
	if node.Nonpersistent {
		origin := lookupOrigin{address: instAddr, binding: bindingLabel(childBoundary), generation: 0}
		outputsVal = outputsVal.withOrigins(origin)
	}
	return seedScopeValue(parentScope, NodeDataSource, node.Address, instKey, outputsVal)
}

func collectRequiredPriorResources(
	prior *state.Snapshot, steps []PlanStep,
) []*state.Entry {
	if prior == nil || len(steps) == 0 {
		return nil
	}
	var out []*state.Entry
	seen := map[string]bool{}
	for i := range steps {
		step := &steps[i]
		need := (step.Decision == DecisionDestroy && step.Kind == NodeResource) ||
			(step.PriorBinding != nil && !sameBinding(step.PriorBinding, step.Binding))
		if !need || seen[step.Address] {
			continue
		}
		if ent := prior.Find(step.Address); ent != nil {
			seen[step.Address] = true
			out = append(out, ent)
		}
	}
	return out
}

func collectDestroyStepResources(
	prior *state.Snapshot, steps []*PlanStep,
) []*state.Entry {
	if prior == nil || len(steps) == 0 {
		return nil
	}
	var out []*state.Entry
	for _, step := range steps {
		if step.Decision == DecisionDestroy && step.Kind == NodeResource {
			if ent := prior.Find(step.Address); ent != nil {
				out = append(out, ent)
			}
		}
	}
	return out
}

func collectPriorLeafResources(prior *state.Snapshot) []*state.Entry {
	if prior == nil {
		return nil
	}
	var out []*state.Entry
	for _, ent := range prior.Entries {
		if !ent.Composite && ent.Category == string(NodeResource) {
			out = append(out, ent)
		}
	}
	return out
}
