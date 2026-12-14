package runtime

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/cloudboss/unobin/pkg/diagnostic"
)

// insideForEachComposite reports whether any composite call site in
// n's ancestry is itself a `@for-each` template. Such nodes are
// planned per-instance by their boundary's planner, not on their own.
func (e *Executor) insideForEachComposite(rs *runState, n *Node) bool {
	if n.Composite == "" {
		return false
	}
	return e.compositeOrder(rs).owners[n.Composite] != ""
}

// planForEachLeaf plans one step per iterable key of a leaf node.
// Each instance evaluates against a child scope with `@each.key` /
// `@each.value` bound, and its state address gets a `['<key>']`
// suffix.
func (e *Executor) planForEachLeaf(
	ctx context.Context, rs *runState, n *Node,
) ([]*PlanStep, error) {
	scope, err := e.enclosingScope(rs, n.Address)
	if err != nil {
		return nil, err
	}
	instances, err := forEachInstancesFor(rs, n.Address, n.ForEach, scope)
	if err != nil {
		return nil, err
	}
	if n.Category() == NodeDataSource {
		return e.planDataInstances(ctx, rs, n, scope, instances)
	}
	var steps []*PlanStep
	for _, key := range sortedKeys(instances) {
		inst := childScopeWithEach(scope, instances[key])
		addr := instanceAddress(n.Address, key)
		step, err := e.planOneInstance(ctx, rs, n, inst, addr)
		if err != nil {
			return nil, diagnostic.Context(fmt.Sprintf("@for-each[%q]", key), err)
		}
		steps = append(steps, step)
	}
	return steps, nil
}

func (e *Executor) planDataInstances(
	ctx context.Context,
	rs *runState,
	n *Node,
	scope *EvalContext,
	instances map[string]evaluatedEntry,
) ([]*PlanStep, error) {
	limit := e.effectiveParallelism()
	if n.LockName != "" {
		limit = 1
	}
	keys := sortedKeys(instances)
	steps := make([]*PlanStep, len(keys))
	if len(keys) == 0 {
		return steps, nil
	}

	type activeRead struct {
		idx  int
		key  string
		read *plannedDataRead
	}
	doneCh := make(chan activeRead, limit)
	stopCh := make(chan struct{})
	var waitWG sync.WaitGroup
	defer func() {
		close(stopCh)
		waitWG.Wait()
	}()

	nextIdx := 0
	inFlight := 0
	for inFlight > 0 || nextIdx < len(keys) {
		for inFlight < limit && nextIdx < len(keys) {
			idx := nextIdx
			key := keys[idx]
			nextIdx++
			inst := childScopeWithEach(scope, instances[key])
			addr := instanceAddress(n.Address, key)
			read, err := e.startPlanData(ctx, rs, n, inst, addr)
			if err != nil {
				return nil, diagnostic.Context(fmt.Sprintf("@for-each[%q]", key), err)
			}
			if read.slot == nil {
				step, err := read.finish(ctx, rs, n)
				if err != nil {
					return nil, diagnostic.Context(fmt.Sprintf("@for-each[%q]", key), err)
				}
				steps[idx] = step
				continue
			}
			inFlight++
			ar := activeRead{idx: idx, key: key, read: read}
			waitWG.Go(func() {
				select {
				case <-ar.read.slot.done:
					select {
					case doneCh <- ar:
					case <-stopCh:
					}
				case <-stopCh:
				}
			})
		}
		if inFlight == 0 {
			break
		}
		select {
		case ar := <-doneCh:
			inFlight--
			step, err := ar.read.finish(ctx, rs, n)
			if err != nil {
				return nil, diagnostic.Context(fmt.Sprintf("@for-each[%q]", ar.key), err)
			}
			steps[ar.idx] = step
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return steps, nil
}

// planForEachComposite expands a `@for-each` composite call site into
// one full subtree per iterable key. For each key it ensures the
// per-instance composite scope (whose Inputs are the args evaluated
// with `@each` bound) is built, then plans every template-internal
// node of the boundary under a per-instance address, finishing with
// the boundary's own per-instance step.
//
// The plan-step order within an instance mirrors topological order:
// internals first, boundary last, so subsequent apply lookups find
// the per-instance scope populated by the time the boundary
// finalizes its outputs.
func (e *Executor) planForEachComposite(
	ctx context.Context, rs *runState, boundary *Node,
) ([]*PlanStep, error) {
	parent, err := e.enclosingScope(rs, boundary.Address)
	if err != nil {
		return nil, err
	}
	instances, err := forEachInstancesFor(rs, boundary.Address, boundary.ForEach, parent)
	if err != nil {
		return nil, err
	}
	internals := e.compositeInternalsInOrder(rs, boundary.Address)
	var steps []*PlanStep
	for _, key := range sortedKeys(instances) {
		instAddr := instanceAddress(boundary.Address, key)
		prior, err := priorEntryForPlan(rs, instAddr, boundary)
		if err != nil {
			return nil, diagnostic.Context(fmt.Sprintf("@for-each[%q]", key), err)
		}
		if _, err := e.ensureCompositeScope(rs, instAddr); err != nil {
			return nil, diagnostic.Context(fmt.Sprintf("@for-each[%q]", key), err)
		}
		for _, internal := range internals {
			if e.pendingReadBlocksNode(rs, internal) {
				if err := e.finishPendingReads(ctx, rs); err != nil {
					return nil, err
				}
			}
			rewritten := rewriteAddress(internal.Address, boundary.Address, instAddr)
			subSteps, err := e.planInternalUnder(ctx, rs, internal, rewritten)
			if err != nil {
				return nil, diagnostic.Context(fmt.Sprintf("@for-each[%q]", key), err)
			}
			for _, step := range subSteps {
				if err := e.notePlannedStep(rs, step); err != nil {
					return nil, err
				}
			}
			steps = append(steps, subSteps...)
		}
		if e.pendingReadBlocksNode(rs, boundary) {
			if err := e.finishPendingReads(ctx, rs); err != nil {
				return nil, err
			}
		}
		scope, _ := e.ensureCompositeScope(rs, instAddr)
		var priorOut map[string]any
		if prior != nil {
			priorOut = prior.Outputs
		}
		compStep, err := e.newCompositePlanStep(rs, boundary, instAddr, scope, priorOut)
		if err != nil {
			return nil, diagnostic.Context(fmt.Sprintf("@for-each[%q]", key), err)
		}
		steps = append(steps, compStep)
	}
	return steps, nil
}

// compositeInternalsInOrder returns every DAG node whose Composite
// chain transitively contains the named boundary, in the run's
// topological order. Nested composites are included.
func (e *Executor) compositeInternalsInOrder(rs *runState, boundary string) []*Node {
	index := e.compositeOrder(rs)
	if node := e.DAG.Nodes[boundary]; node != nil && node.IsComposite() && node.ForEach != nil {
		return index.internals[boundary]
	}
	var out []*Node
	for _, addr := range rs.order {
		node := e.DAG.Nodes[addr]
		if node == nil {
			continue
		}
		for parent := node.Composite; parent != ""; {
			if parent == boundary {
				out = append(out, node)
				break
			}
			ancestor := e.DAG.Nodes[parent]
			if ancestor == nil {
				break
			}
			parent = ancestor.Composite
		}
	}
	return out
}

func (e *Executor) compositeOrder(rs *runState) *compositeOrder {
	if rs.compositeOrder == nil {
		rs.compositeOrder = buildCompositeOrder(e.DAG.Nodes, rs.order)
	}
	return rs.compositeOrder
}

// rewriteAddress substitutes the for-each boundary's template address
// with its per-instance form everywhere it appears as a prefix in
// addr. The boundary itself reduces to instAddr; an internal at
// `<boundary>/<inner>` becomes `<instAddr>/<inner>`.
func rewriteAddress(addr, boundary, instAddr string) string {
	if addr == boundary {
		return instAddr
	}
	prefix := boundary + "/"
	if strings.HasPrefix(addr, prefix) {
		return instAddr + "/" + addr[len(prefix):]
	}
	return addr
}

// planInternalUnder plans an internal node of a `@for-each`
// composite at its per-instance address. A leaf's scope comes from
// the cached per-instance composite scope (built lazily via
// enclosingScope when its body is evaluated); a nested boundary
// builds its own scope, whose Inputs are its call args evaluated
// against the enclosing instance.
func (e *Executor) planInternalUnder(
	ctx context.Context, rs *runState, n *Node, addr string,
) ([]*PlanStep, error) {
	if n.IsComposite() {
		prior, err := priorEntryForPlan(rs, addr, n)
		if err != nil {
			return nil, err
		}
		own, err := e.ensureCompositeScope(rs, addr)
		if err != nil {
			return nil, err
		}
		var priorOut map[string]any
		if prior != nil {
			priorOut = prior.Outputs
		}
		compStep, err := e.newCompositePlanStep(rs, n, addr, own, priorOut)
		if err != nil {
			return nil, err
		}
		return []*PlanStep{compStep}, nil
	}
	scope, err := e.enclosingScope(rs, addr)
	if err != nil {
		return nil, err
	}
	if scope == nil {
		return nil, fmt.Errorf("internal %q: no scope", addr)
	}
	if n.Category() == NodeLibraryConfig {
		step, err := e.planConfigNode(rs, n, addr)
		if err != nil {
			return nil, err
		}
		return []*PlanStep{step}, nil
	}
	step, err := e.planOneInstance(ctx, rs, n, scope, addr)
	if err != nil {
		return nil, err
	}
	return []*PlanStep{step}, nil
}
