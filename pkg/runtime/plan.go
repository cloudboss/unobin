package runtime

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/cloudboss/unobin/pkg/diagnostic"
	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

// PendingValue marks a position in a plan step's recorded inputs where a
// forward reference kept the value from resolving at plan time. It holds the
// upstream source addresses the expression reads, so the plan renderer shows
// `<resource.X.field>` at the value's real position, including inside a list
// or object, rather than collapsing the whole field to one marker. It is
// recorded for planning and display only: Eval treats it as unavailable when
// it appears in a composite's plan-time scope, withoutPending resets every
// unresolved field for decisions, and knownFields removes it before a resource
// or apply premise check receives it.
type PendingValue struct {
	Refs []string
}

// IsPendingValue reports whether the value itself is unknown.
func IsPendingValue(value any) bool {
	_, pending := value.(PendingValue)
	return pending
}

func pendingValueRefs(value any) ([]string, bool) {
	var refs []string
	found := false
	var visit func(any)
	visit = func(current any) {
		switch current := current.(type) {
		case PendingValue:
			found = true
			refs = append(refs, current.Refs...)
		case []any:
			for _, element := range current {
				visit(element)
			}
		case map[string]any:
			keys := make([]string, 0, len(current))
			for key := range current {
				keys = append(keys, key)
			}
			slices.Sort(keys)
			for _, key := range keys {
				visit(current[key])
			}
		}
	}
	visit(value)
	return dedupe(refs), found
}

func unresolvedInputRefs(inputs map[string]any) map[string][]string {
	var unresolved map[string][]string
	for name, value := range inputs {
		refs, pending := pendingValueRefs(value)
		if !pending {
			continue
		}
		if unresolved == nil {
			unresolved = map[string][]string{}
		}
		unresolved[name] = refs
	}
	return unresolved
}

// planEvalBody evaluates a body field by field against the plan-time scope. A
// field that resolves cleanly contributes its evaluated value to inputs. A
// field whose evaluation hits ErrEvalNotFound (because an upstream resource,
// action, or data source has not run yet) keeps its partial structure with a
// PendingValue at each unresolved position, and its referenced source
// addresses are recorded in unresolved. Apply re-evaluates the body against
// the live scope and returns a real error if a reference is genuinely invalid.
func planEvalBody(body lang.Expr, ec *EvalContext) (map[string]any, map[string][]string, error) {
	obj, ok := body.(*lang.ObjectLit)
	if !ok {
		return nil, nil, fmt.Errorf("body must be an object literal")
	}
	inputs := make(map[string]any, len(obj.Fields))
	var unresolved map[string][]string
	var locals map[string]lang.Expr
	if ec != nil && ec.locals != nil {
		locals = ec.locals.exprs
	}
	for _, fld := range obj.Fields {
		if fld.Key.Kind != lang.FieldIdent || fld.Key.IsMeta() {
			continue
		}
		val, err := Eval(fld.Value, ec)
		if err == nil {
			inputs[fld.Key.Name] = val
			continue
		}
		if !errors.Is(err, ErrEvalNotFound) {
			return nil, nil, diagnostic.Context(fmt.Sprintf("field %q", fld.Key.Name), err)
		}
		value, refs, err := partialValue(fld.Value, ec, locals)
		if err != nil {
			return nil, nil, diagnostic.Context(fmt.Sprintf("field %q", fld.Key.Name), err)
		}
		if len(refs) == 0 {
			inputs[fld.Key.Name] = nil
			continue
		}
		inputs[fld.Key.Name] = value
		if unresolved == nil {
			unresolved = map[string][]string{}
		}
		unresolved[fld.Key.Name] = refs
	}
	return inputs, unresolved, nil
}

// partialValue rebuilds a body field whose full evaluation hit a forward
// reference. It descends array and object literals, expands whole-value local
// references, and chooses a conditional branch when its condition is known.
// Resolved elements keep their values; unresolved elements become PendingValue
// markers at their real positions. Expressions that cannot be reduced safely
// remain one PendingValue holding the addresses they read. Constraints can
// inspect known parts of the result; withoutPending discards the whole field
// for plan decisions.
func partialValue(
	e lang.Expr,
	ec *EvalContext,
	locals map[string]lang.Expr,
) (any, []string, error) {
	evaluator := partialEvaluator{
		ec:        ec,
		locals:    locals,
		expanding: map[string]bool{},
	}
	return evaluator.value(e)
}

type partialEvaluator struct {
	ec        *EvalContext
	locals    map[string]lang.Expr
	expanding map[string]bool
	literal   bool
}

func (p *partialEvaluator) value(e lang.Expr) (any, []string, error) {
	switch v := e.(type) {
	case *lang.ArrayLit:
		out := make([]any, len(v.Elements))
		var refs []string
		for i, el := range v.Elements {
			value, elementRefs, err := p.element(el)
			if err != nil {
				return nil, nil, diagnostic.Context(fmt.Sprintf("index %d", i), err)
			}
			out[i] = value
			refs = append(refs, elementRefs...)
		}
		return out, dedupe(refs), nil
	case *lang.ObjectLit:
		out := make(map[string]any, len(v.Fields))
		var refs []string
		for _, fld := range v.Fields {
			var key string
			switch {
			case fld.Key.Kind == lang.FieldIdent && !fld.Key.IsMeta():
				key = fld.Key.Name
			case fld.Key.Kind == lang.FieldString:
				key = fld.Key.String
			default:
				continue
			}
			value, fieldRefs, err := p.element(fld.Value)
			if err != nil {
				return nil, nil, diagnostic.Context(fmt.Sprintf("key %q", key), err)
			}
			out[key] = value
			refs = append(refs, fieldRefs...)
		}
		return out, dedupe(refs), nil
	case *lang.Conditional:
		cond, err := Eval(v.Cond, p.ec)
		if err != nil {
			if !errors.Is(err, ErrEvalNotFound) {
				return nil, nil, err
			}
			break
		}
		b, ok := cond.(bool)
		if !ok {
			return nil, nil, fmt.Errorf(
				"eval: if: condition must be a boolean, got %s",
				lang.TypeMessage(cond),
			)
		}
		if b {
			return p.element(v.Then)
		}
		return p.element(v.Else)
	case *lang.DotPath:
		if value, refs, err, ok := p.local(v); ok {
			return value, refs, err
		}
		if value, err := evalDotPath(v, p.ec); err == nil && !IsPendingValue(value) {
			if refs, pending := pendingValueRefs(value); pending {
				return value, refs, nil
			}
		}
	case *lang.Comprehension:
		values, refs, err := p.comprehension(v)
		if values != nil || err != nil {
			return values, refs, err
		}
	}
	if p.literal {
		return PendingValue{}, nil, nil
	}
	refs, err := pendingRefs(e, p.ec, p.locals)
	if err != nil {
		return nil, nil, err
	}
	return PendingValue{Refs: refs}, refs, nil
}

func (p *partialEvaluator) comprehension(n *lang.Comprehension) (any, []string, error) {
	source, refs, err := p.element(n.Source)
	if err != nil || IsPendingValue(source) {
		return nil, nil, err
	}
	bindings, err := comprehensionBindings(source, n.Names)
	if err != nil {
		return nil, nil, err
	}
	evalValue := func(expr lang.Expr, scope *EvalContext) (any, error) {
		item := *p
		item.ec = scope
		value, itemRefs, err := item.element(expr)
		refs = append(refs, itemRefs...)
		return value, err
	}
	var values any
	if n.Kind == lang.CompMap {
		values, err = evalMapComp(n, bindings, p.ec, evalValue)
	} else {
		values, err = evalListComp(n, bindings, p.ec, evalValue)
	}
	if errors.Is(err, ErrEvalNotFound) {
		return nil, nil, nil
	}
	return values, dedupe(refs), err
}

func (p *partialEvaluator) local(
	path *lang.DotPath,
) (any, []string, error, bool) {
	if path.Root.Name != "local" ||
		len(path.Segments) == 0 ||
		path.Segments[0].Name == "" {
		return nil, nil, nil, false
	}
	name := path.Segments[0].Name
	expr, ok := p.locals[name]
	if !ok {
		return nil, nil, nil, false
	}
	if p.expanding[name] {
		return nil, nil, fmt.Errorf(
			"eval: local %q refers to itself through a cycle",
			name,
		), true
	}
	p.expanding[name] = true
	defer delete(p.expanding, name)
	return p.at(expr, path.Segments[1:])
}

func (p *partialEvaluator) at(
	e lang.Expr,
	segments []lang.DotSegment,
) (any, []string, error, bool) {
	if len(segments) == 0 {
		value, refs, err := p.element(e)
		return value, refs, err, true
	}
	switch v := e.(type) {
	case *lang.ObjectLit:
		name := dotSegmentKey(segments[0])
		if name == "" {
			return nil, nil, nil, false
		}
		field := objectField(v, name)
		if field == nil {
			return nil, nil, nil, false
		}
		return p.at(field, segments[1:])
	case *lang.Conditional:
		cond, err := Eval(v.Cond, p.ec)
		if err != nil {
			if errors.Is(err, ErrEvalNotFound) {
				return nil, nil, nil, false
			}
			return nil, nil, err, true
		}
		b, ok := cond.(bool)
		if !ok {
			return nil, nil, fmt.Errorf(
				"eval: if: condition must be a boolean, got %s",
				lang.TypeMessage(cond),
			), true
		}
		if b {
			return p.at(v.Then, segments)
		}
		return p.at(v.Else, segments)
	case *lang.DotPath:
		value, refs, err := p.element(graftDotPath(v, segments))
		return value, refs, err, true
	default:
		return nil, nil, nil, false
	}
}

func (p *partialEvaluator) element(e lang.Expr) (any, []string, error) {
	value, err := Eval(e, p.ec)
	if err == nil {
		return value, nil, nil
	}
	if !p.literal && !errors.Is(err, ErrEvalNotFound) {
		return nil, nil, err
	}
	value, refs, err := p.value(e)
	if p.literal && err != nil {
		return PendingValue{}, nil, nil
	}
	return value, refs, err
}

// withoutPending returns inputs with every still-unresolved field reset to
// nil, the form the plan walk's decisions, decode, and trigger hashing expect.
// Display placeholders live only in a step's recorded Inputs; a field waiting
// on an upstream reads as nil here, exactly as a wholly unevaluated field did
// before partial structure was kept.
func withoutPending(inputs map[string]any, unresolved map[string][]string) map[string]any {
	if len(unresolved) == 0 {
		return inputs
	}
	out := maps.Clone(inputs)
	for name := range unresolved {
		out[name] = nil
	}
	return out
}

// Decision tags one node's planned action.
type Decision string

const (
	DecisionCreate  Decision = "create"
	DecisionUpdate  Decision = "update"
	DecisionReplace Decision = "replace"
	DecisionDestroy Decision = "destroy"
	DecisionNoOp    Decision = "no-op"
	DecisionRerun   Decision = "rerun"
	DecisionSkip    Decision = "skip"
	DecisionRead    Decision = "read"
	DecisionEval    Decision = "eval"
)

// PlanStep records one node's planned action. For resources, Inputs is
// the evaluated body. PriorOutputs is what state holds (nil for create
// or destroy of a resource that is not found). ObservedOutputs is what
// Resource.Read returned at plan time; it differs from PriorOutputs
// when the resource has drifted out of band. For actions, TriggerHash
// is the hash that determines whether to rerun or skip.
//
// UnresolvedInputs names fields that depend on outputs unavailable until apply.
// Each entry maps the field name to the source-side paths the body reads.
type PlanStep struct {
	Address string         `json:"address"`
	Kind    Category       `json:"node-kind"`
	Binding *state.Binding `json:"binding,omitempty"`

	// Composite marks a step whose apply finalizes a composite call
	// site (a boundary) rather than a primitive leaf. A boundary's Kind
	// is its own resource/data/action kind, so the runtime cannot
	// tell it from a leaf by Kind alone; Node.IsComposite has source
	// body metadata, but a step has no body, so the bit is stored
	// explicitly in the plan file.
	Composite bool `json:"composite,omitempty"`

	Decision         Decision            `json:"decision"`
	Inputs           map[string]any      `json:"inputs,omitempty"`
	Configuration    map[string]any      `json:"configuration,omitempty"`
	UnresolvedInputs map[string][]string `json:"unresolved-inputs,omitempty"`

	// DeferredConfig names the library-config node whose pending evaluation
	// kept this node's read from running at plan. Apply reads the target when
	// configuration resolves, before selecting a permitted operation.
	DeferredConfig string `json:"deferred-config,omitempty"`

	// PriorInputs is the body the last apply evaluated, recorded so the plan
	// can show a changed field as `old -> new` rather than the new value
	// alone. Nil for a create, where there is no prior to compare against.
	PriorInputs map[string]any `json:"prior-inputs,omitempty"`
	// PriorConfiguration is the configuration recorded with the prior target.
	PriorConfiguration map[string]any `json:"prior-configuration,omitempty"`

	PriorBinding    *state.Binding `json:"prior-binding,omitempty"`
	PriorOutputs    map[string]any `json:"prior-outputs,omitempty"`
	ObservedOutputs map[string]any `json:"observed-outputs,omitempty"`
	TriggerHash     string         `json:"trigger-hash,omitempty"`

	// ReplacementReasons names the canonical fields that require recreation.
	ReplacementReasons []string `json:"replacement-reasons,omitempty"`

	// AllowedDecisions records the operations permitted after pending values resolve.
	AllowedDecisions          []Decision `json:"allowed-decisions,omitempty"`
	PendingReplacementReasons []string   `json:"pending-replacement-reasons,omitempty"`

	// ExpectedStableID identifies the provider object observed during planning.
	ExpectedStableID *string `json:"expected-stable-id,omitempty"`

	// DependsOn carries a destroy step's recorded dependencies from
	// prior state. Apply reverses these edges so a resource is deleted
	// before the resources it depended on.
	DependsOn []string `json:"depends-on,omitempty"`

	// AlreadyGone marks a destroy step whose resource was already
	// absent when the plan read it. Apply drops the entry from state
	// without calling Delete.
	AlreadyGone bool `json:"already-gone,omitempty"`

	// SensitiveInputs names fields declared sensitive by the destination
	// type or whose value expression reads from a sensitive source.
	// Renderers replace the value with a placeholder.
	SensitiveInputs []string `json:"sensitive-inputs,omitempty"`

	// SensitiveOutputs names the output fields of this step that are
	// sensitive. For a primitive resource/action it comes from the
	// library schema's tagged fields; for a composite call site it
	// comes from the composite type's `@sensitive` markers and from
	// propagation through its body.
	SensitiveOutputs []string `json:"sensitive-outputs,omitempty"`

	// regeneratesOutputs marks steps that may create a new object. Updates
	// instead use mayChangeOutputs to keep computed outputs pending.
	regeneratesOutputs bool

	// mayChangeOutputs marks a step whose planned action could leave
	// any output different from prior state (changed resource inputs,
	// an action rerun). A data source reading behind an @depends-on
	// target waits for apply while this is set, even with settled
	// inputs. Plan-walk state only; not part of the plan file.
	mayChangeOutputs bool
}

// Drift reports whether the resource's observed outputs differ from
// the outputs in prior state. False for steps with no prior or no
// observation (Create, Destroy, Gone).
func (s *PlanStep) Drift() bool {
	if len(s.PriorOutputs) == 0 || len(s.ObservedOutputs) == 0 {
		return false
	}
	return !sameInputs(s.PriorOutputs, s.ObservedOutputs)
}

// Gone reports whether a resource with prior state was missing in the
// cloud at plan time. Encoded as Create with PriorOutputs set.
func (s *PlanStep) Gone() bool {
	return s.Kind == NodeResource &&
		s.Decision == DecisionCreate &&
		len(s.PriorOutputs) > 0
}

type PlannedEntryMove struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// Plan is the readonly result of computing what an apply would do.
// StateRev is the snapshot rev the plan was computed against. Apply
// rejects the plan when the current rev no longer matches. Inputs
// captures the validated root inputs so apply can rebuild the same
// eval scope without re-reading the stack file.
type Plan struct {
	Factory    state.FactoryInfo
	Stack      string
	StateRev   string
	Inputs     map[string]any
	Steps      []*PlanStep
	StateMoves []PlannedEntryMove

	// Backend names the state backend the plan was computed against,
	// so apply can reconstruct the same backend without re-reading
	// the stack file. A nil value means the resolver's default (the local
	// backend under .unobin/state) was used.
	Backend *StateRef

	// Parallelism is the in-flight cap apply should honor. Zero means
	// the runtime's DefaultParallelism applies.
	Parallelism int

	// Destroy marks a teardown plan: every step is a destroy and apply
	// evaluates no outputs.
	Destroy bool
}

// Plan walks the DAG against prior state and returns the planned
// actions per node. Resources with prior state get their Read method
// invoked so the plan can report drift; no CRUD methods (Create,
// Update, Replace, Delete) are called and no actions run. Inputs that
// reference outputs of nodes about to run are evaluated against the
// prior state where available.
func (e *Executor) Plan(ctx context.Context) (*Plan, error) {
	if e.Store == nil {
		return nil, errors.New("executor: Store is required")
	}
	rs, err := e.initRun(ctx)
	if err != nil {
		return nil, err
	}
	defer rs.operation.finish()
	ctx = rs.operation.ctx
	plan := &Plan{
		Factory:     e.Factory,
		Stack:       e.Store.Stack(),
		StateRev:    rs.priorRevision,
		Inputs:      e.Inputs,
		Parallelism: e.Parallelism,
		Destroy:     e.Destroy,
	}
	moves, err := e.applySourceEntryMoves(rs)
	if err != nil {
		return nil, err
	}
	plan.StateMoves = moves
	if err := e.seedPriorInternalConfigurations(rs, rs.prior, e.Inputs); err != nil {
		return nil, err
	}

	// Seed the EvalContext with prior outputs so downstream evaluation
	// has something to bind to even when an upstream node would change.
	if err := e.seedFromPriorState(rs); err != nil {
		return nil, err
	}

	sensitivity := e.sensitivityAnalyzer()

	// A destroy plan wants nothing from source, so the desired-state
	// walk is skipped. With no live addresses, every prior leaf below
	// becomes a destroy step.
	liveAddresses := make(map[string]bool)
	var constraintErrs []error
	if !e.Destroy {
		rs.planning = true
		rs.plannedByDeclaration = map[string][]*PlanStep{}
		for _, addr := range rs.order {
			node := e.DAG.Nodes[addr]
			if e.pendingReadBlocksNode(rs, node) {
				if err := e.finishPendingReads(ctx, rs); err != nil {
					return nil, err
				}
			}
			steps, err := e.planNodeSteps(ctx, rs, node)
			if err != nil {
				return nil, diagnostic.Context(addr, err)
			}
			for _, step := range steps {
				declaration := e.DAG.Nodes[declarationAddress(step.Address)]
				step.SensitiveInputs = sensitivity.stepSensitiveInputs(declaration)
				step.SensitiveOutputs = sensitivity.sensitiveOutputs(declaration)
				plan.Steps = append(plan.Steps, step)
				liveAddresses[step.Address] = true
				if err := e.notePlannedStep(rs, step); err != nil {
					return nil, diagnostic.Context(step.Address, err)
				}
				for _, err := range e.checkStepConstraints(rs, step, step.Inputs) {
					constraintErrs = append(constraintErrs, fmt.Errorf("%s: %v", step.Address, err))
				}
				constraintErrs = append(constraintErrs, e.checkCompositeConstraints(rs, step)...)
			}
		}

		if err := e.finishPendingReads(ctx, rs); err != nil {
			return nil, err
		}
		upgradeActionRerun(plan.Steps, e.DAG, newScopeLocals(e.rootLocalExprs(), e.DAG.Nodes))
	}

	if len(constraintErrs) > 0 {
		return nil, errors.Join(constraintErrs...)
	}

	// A normal plan deletes only orphaned primitive resources. Other orphaned
	// entries are pruned. A destroy plan removes every entry.
	if rs.prior != nil {
		for _, prior := range rs.prior.Entries {
			if liveAddresses[prior.Address] {
				continue
			}
			kind, composite, ok := destroyEntryClassification(prior)
			if !ok {
				continue
			}
			if !e.Destroy && (prior.Composite || prior.Category != string(NodeResource)) {
				continue
			}
			plan.Steps = append(plan.Steps, &PlanStep{
				Address:            prior.Address,
				Kind:               kind,
				Binding:            bindingFromEntry(prior),
				Composite:          composite,
				Decision:           DecisionDestroy,
				Inputs:             prior.Inputs,
				PriorInputs:        prior.Inputs,
				PriorOutputs:       prior.Outputs,
				PriorConfiguration: prior.Configuration,
				DependsOn:          prior.DependsOn,
				SensitiveInputs:    prior.SensitiveInputs,
				SensitiveOutputs:   prior.SensitiveOutputs,
			})
		}
	}
	if err := e.readDestroySteps(ctx, rs, plan.Steps); err != nil {
		return nil, err
	}
	return plan, nil
}

// Composite destroy steps retain an empty node kind in the plan encoding.
// Their composite marker selects state removal without a provider lifecycle.
func destroyEntryClassification(entry *state.Entry) (kind Category, composite, ok bool) {
	switch Category(entry.Category) {
	case NodeResource, NodeAction, NodeDataSource:
		if entry.Composite {
			return "", true, true
		}
		return Category(entry.Category), false, true
	}
	return "", false, false
}

// readDestroySteps reads each destroy step's resource so the plan can
// tell an already-absent resource from one that still needs deleting.
// A read that comes back not-found marks the step AlreadyGone, so apply
// drops the entry without calling Delete. Reads run in parallel up to
// effectiveParallelism. This keeps destroy on the same "plan reads
// every resource with prior state" footing as a normal plan, and
// covers orphan destroys in a normal plan as well as a full teardown.
func (e *Executor) readDestroySteps(
	ctx context.Context, rs *runState, steps []*PlanStep,
) error {
	var jobs []*PlanStep
	for _, s := range steps {
		// Only resources have something in the world to read; action
		// and library-call records are removed without a read.
		if s.Decision == DecisionDestroy && s.Kind == NodeResource {
			jobs = append(jobs, s)
		}
	}
	if len(jobs) == 0 {
		return nil
	}
	gone := make([]bool, len(jobs))
	errs := make([]error, len(jobs))
	sem := make(chan struct{}, e.effectiveParallelism())
	var wg sync.WaitGroup
	for i, s := range jobs {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			gone[i], errs[i] = guard("reading this resource", true, func() (bool, error) {
				return e.readDestroyTarget(ctx, rs, s)
			})
		})
	}
	wg.Wait()
	for i, s := range jobs {
		if errs[i] != nil {
			return diagnostic.Context(s.Address+": read", errs[i])
		}
		s.AlreadyGone = gone[i]
	}
	return nil
}

// readDestroyTarget resolves a destroy step's library from its binding
// and reads the resource, reporting whether it is already gone. It
// needs no DAG node, so it works for an orphan whose source has been
// removed as well as for a full teardown.
func (e *Executor) readDestroyTarget(
	ctx context.Context, rs *runState, step *PlanStep,
) (bool, error) {
	alias, typeName, ok := stepBindingParts(step)
	if !ok {
		return false, fmt.Errorf("missing binding for %q", step.Address)
	}
	lib, ok := e.librariesForAddress(rs, step.Address)[alias]
	if !ok {
		return false, fmt.Errorf("library %q is not imported", alias)
	}
	rt, ok := lib.Resources[typeName]
	if !ok {
		return false, fmt.Errorf("library %s has no resource %q", alias, typeName)
	}
	cfg, err := e.configForStateAddress(rs, step.Address, alias)
	if err != nil {
		return false, err
	}
	prior := resourcePrior{
		Inputs:        step.PriorInputs,
		Outputs:       step.PriorOutputs,
		Configuration: step.PriorConfiguration,
	}
	observed, err := e.readObserved(ctx, rt, alias, cfg, prior)
	if errors.Is(err, ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	expected, err := stableIDForObservation(rt, prior.Inputs, prior.Outputs, observed)
	if err != nil {
		return false, err
	}
	step.ExpectedStableID = expected
	return false, nil
}

// planNodeSteps wraps planNode so a single per-node planner can emit
// multiple steps. A `@for-each` template (resource, action, data
// source, or composite) fans out into one step per instance;
// everything else returns a one-element slice (or nil to skip the
// node). Nodes inside a `@for-each` composite are skipped here: their
// boundary's planner emits per-instance subtrees for them.
func (e *Executor) planNodeSteps(
	ctx context.Context, rs *runState, n *Node,
) ([]*PlanStep, error) {
	if e.insideForEachComposite(rs, n) {
		return nil, nil
	}
	if n.ForEach != nil {
		if n.IsComposite() {
			return e.planForEachComposite(ctx, rs, n)
		}
		return e.planForEachLeaf(ctx, rs, n)
	}
	step, err := e.planNode(ctx, rs, n)
	if err != nil {
		return nil, err
	}
	if step == nil {
		return nil, nil
	}
	return []*PlanStep{step}, nil
}

// resourceRegistration returns the registration backing a resource
// node, with an error naming a missing import or type.
func (e *Executor) resourceRegistration(n *Node) (ResourceRegistration, error) {
	lib, ok := e.librariesFor(n)[n.Alias]
	if !ok {
		return nil, fmt.Errorf("library %q is not imported", n.Alias)
	}
	rt, ok := lib.Resources[n.Export()]
	if !ok {
		return nil, fmt.Errorf("library %s has no resource %q", n.Alias, n.Export())
	}
	return rt, nil
}

// actionRegistration mirrors resourceRegistration for actions.
func (e *Executor) actionRegistration(n *Node) (ActionRegistration, error) {
	lib, ok := e.librariesFor(n)[n.Alias]
	if !ok {
		return nil, fmt.Errorf("library %q is not imported", n.Alias)
	}
	at, ok := lib.Actions[n.Export()]
	if !ok {
		return nil, fmt.Errorf("library %s has no action %q", n.Alias, n.Export())
	}
	return at, nil
}

// dataRegistration mirrors resourceRegistration for data sources.
func (e *Executor) dataRegistration(n *Node) (DataSourceRegistration, error) {
	lib, ok := e.librariesFor(n)[n.Alias]
	if !ok {
		return nil, fmt.Errorf("library %q is not imported", n.Alias)
	}
	dt, ok := lib.DataSources[n.Export()]
	if !ok {
		return nil, fmt.Errorf("library %s has no data source %q", n.Alias, n.Export())
	}
	return dt, nil
}

// planOneInstance plans one instance of a leaf node against scope at
// addr, resolving the node's registration by kind. The plain path
// passes the node's own address; the for-each path passes a child
// scope with `@each` bound and a `['<key>']` address.
func (e *Executor) planOneInstance(
	ctx context.Context, rs *runState, n *Node, scope *EvalContext, addr string,
) (*PlanStep, error) {
	switch n.Category() {
	case NodeResource:
		rt, err := e.resourceRegistration(n)
		if err != nil {
			return nil, err
		}
		return e.planOneResource(rs, n, rt, scope, addr)
	case NodeAction:
		if _, err := e.actionRegistration(n); err != nil {
			return nil, err
		}
		return e.planOneAction(rs, n, scope, addr)
	case NodeDataSource:
		if _, err := e.dataRegistration(n); err != nil {
			return nil, err
		}
		return e.planOneData(ctx, rs, n, scope, addr)
	}
	return nil, fmt.Errorf("%s: unsupported node kind %q", addr, n.Category())
}

func (e *Executor) seedFromPriorState(rs *runState) error {
	if rs.prior == nil {
		return nil
	}
	for _, ent := range rs.prior.Entries {
		if ent.Composite {
			continue
		}
		switch Category(ent.Category) {
		case NodeAction:
			scope, err := e.priorEntryScope(rs, ent.Address)
			if errors.Is(err, ErrEvalNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			if scope == nil {
				continue
			}
			tmpl, instKey := splitInstanceAddress(ent.Address)
			if instKey == "" {
				seedAddress(scope.Actions, tmpl, ent.Outputs)
			} else {
				seedAddressInstance(scope.Actions, tmpl, instKey, ent.Outputs)
			}
		case NodeResource:
			scope, err := e.priorEntryScope(rs, ent.Address)
			if errors.Is(err, ErrEvalNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			if scope == nil {
				continue
			}
			tmpl, instKey := splitInstanceAddress(ent.Address)
			if instKey == "" {
				seedAddress(scope.Resources, tmpl, ent.Outputs)
			} else {
				seedAddressInstance(scope.Resources, tmpl, instKey, ent.Outputs)
			}
		}
	}
	return nil
}

func (e *Executor) notePlannedStep(rs *runState, step *PlanStep) error {
	if rs.plannedAddresses[step.Address] {
		return nil
	}
	if err := e.seedStepAttrs(rs, step); err != nil {
		return err
	}
	if rs.plannedByDeclaration == nil {
		rs.plannedByDeclaration = map[string][]*PlanStep{}
	}
	if rs.plannedAddresses == nil {
		rs.plannedAddresses = map[string]bool{}
	}
	declaration := declarationAddress(step.Address)
	rs.plannedByDeclaration[declaration] = append(rs.plannedByDeclaration[declaration], step)
	rs.plannedAddresses[step.Address] = true
	return nil
}

// seedStepAttrs makes a planned leaf node's attribute view visible to
// the nodes that follow it in the topological walk, so a body that
// reads an input of an upstream node resolves it at plan time rather
// than deferring to apply. The view is the node's known inputs laid
// under any prior outputs, matching the apply-time merge. Only inputs
// that are actually known are seeded: a field still waiting on an
// upstream is left out so a reader sees it as unknown-until-apply
// rather than a misleading nil. A composite boundary seeds its
// declared outputs as far as they evaluate; a destroy seeds nothing.
func (e *Executor) seedStepAttrs(rs *runState, step *PlanStep) error {
	if step.Decision == DecisionDestroy {
		return nil
	}
	if step.Composite {
		return e.seedCompositeOutputs(rs, step)
	}
	switch step.Kind {
	case NodeResource, NodeDataSource, NodeAction:
	default:
		return nil
	}
	scope, err := e.enclosingScope(rs, step.Address)
	if err != nil || scope == nil {
		return err
	}
	tmpl, instKey := splitInstanceAddress(step.Address)
	target := scopeMapForCategory(scope, step.Kind)
	// A data source read during the plan seeds what it observed; at
	// this point in the walk a resource's drift read has not run yet,
	// so resources still seed their prior outputs. A step whose apply
	// regenerates the object seeds none: every prior output dies with
	// it, so readers wait instead. An update preserves the object, so
	// its computed-only outputs stay readable; its declared fields come
	// from the body, since a same-named prior output echoes exactly the
	// value the update is about to set.
	outputs := step.PriorOutputs
	if step.ObservedOutputs != nil {
		outputs = step.ObservedOutputs
	}
	if step.regeneratesOutputs || step.mayChangeOutputs {
		outputs = nil
	}
	attrs := mergeAttrs(knownFields(step, step.Inputs), outputs)
	if instKey == "" {
		seedAddress(target, tmpl, attrs)
	} else {
		seedAddressInstance(target, tmpl, instKey, attrs)
	}
	return nil
}

// seedCompositeOutputs makes a composite boundary's outputs visible
// to the nodes that follow it in the walk. The boundary plans after
// its internals, so its scope already holds what each internal
// seeded; the outputs block is reduced against that scope and the
// result seeded at the call site in the boundary's enclosing scope.
// A field reading a value not yet known remains a PendingValue, so a
// reader of it waits for apply exactly as it would for the internal itself.
func (e *Executor) seedCompositeOutputs(rs *runState, step *PlanStep) error {
	node, ok := e.DAG.Nodes[declarationAddress(step.Address)]
	if !ok || !node.IsComposite() {
		return nil
	}
	scope, ok := rs.composites[step.Address]
	if !ok || scope == nil {
		return nil
	}
	outputs, err := planCompositeOutputs(node, scope)
	if err != nil {
		return err
	}
	if outputs == nil {
		return nil
	}
	parent, err := e.enclosingScope(rs, step.Address)
	if err != nil {
		return err
	}
	target := scopeMapForCategory(parent, node.Category())
	tmpl, instKey := splitInstanceAddress(step.Address)
	if instKey == "" {
		seedAddress(target, tmpl, outputs)
	} else {
		seedAddressInstance(target, tmpl, instKey, outputs)
	}
	return nil
}

// knownFields returns inputs minus the fields the step left
// unresolved at plan time. Seeding omits them so a reader sees
// unknown-until-apply instead of a misleading nil, and the apply
// premise check skips them since they are expected to settle there.
func knownFields(step *PlanStep, inputs map[string]any) map[string]any {
	if len(step.UnresolvedInputs) == 0 {
		return inputs
	}
	known := make(map[string]any, len(inputs))
	for name, value := range inputs {
		if _, pending := step.UnresolvedInputs[name]; pending {
			continue
		}
		known[name] = value
	}
	return known
}

// Removed instances do not seed values into the live plan's environments.
func (e *Executor) priorEntryScope(rs *runState, addr string) (*EvalContext, error) {
	callSite := DirectParent(addr)
	if callSite == "" {
		return rs.eval, nil
	}
	if _, ok := e.DAG.Nodes[declarationAddress(callSite)]; !ok {
		return nil, nil
	}
	scope, err := e.enclosingScope(rs, addr)
	if err != nil {
		if errors.Is(err, ErrInstanceGone) {
			return nil, nil
		}
		return nil, err
	}
	return scope, nil
}

func seedAddress(target map[string]any, addr string, value map[string]any) {
	path, ok := addressValuePath(addr)
	if !ok {
		return
	}
	seedPath(target, path, value)
}

func seedAddressInstance(target map[string]any, addr, key string, value map[string]any) {
	path, ok := addressValuePath(addr)
	if !ok {
		return
	}
	seedPathInstance(target, path, key, value)
}

func seedPath(target map[string]any, path []string, value map[string]any) {
	if len(path) == 0 {
		return
	}
	m := target
	for _, part := range path[:len(path)-1] {
		m = getOrCreate(m, part)
	}
	m[path[len(path)-1]] = value
}

func seedPathInstance(target map[string]any, path []string, key string, value map[string]any) {
	if len(path) == 0 {
		return
	}
	m := target
	for _, part := range path {
		m = getOrCreate(m, part)
	}
	m[key] = value
}

// SplitInstanceAddress separates a `<template>['<key>']` address into
// its template part and the instance key. Non-instance addresses
// return unchanged with an empty key.
func SplitInstanceAddress(addr string) (template, key string) {
	return splitInstanceAddress(addr)
}

// splitInstanceAddress is the package-internal version used by Plan
// and ApplyPlan. It is also exposed via SplitInstanceAddress for the
// renderer in `pkg/factorycli`.
func splitInstanceAddress(addr string) (template, key string) {
	if template, key, ok := splitEntryKey(addr); ok {
		return template, key
	}
	return addr, ""
}

// isUpstreamChange reports whether the named decision implies the
// referenced node's outputs may differ from what's in prior state.
func isUpstreamChange(d Decision) bool {
	switch d {
	case DecisionCreate, DecisionUpdate, DecisionReplace, DecisionDestroy, DecisionRerun:
		return true
	}
	return false
}

func (e *Executor) planConfigNode(rs *runState, n *Node, address string) (*PlanStep, error) {
	step := &PlanStep{Address: address, Kind: n.Category(), Decision: DecisionEval}
	scope, err := e.enclosingScope(rs, address)
	if err != nil {
		return nil, err
	}
	var inputs map[string]any
	if _, ok := n.Body.(*lang.ObjectLit); ok {
		var unresolved map[string][]string
		inputs, unresolved, err = planEvalBody(n.Body, scope)
		if err != nil {
			return nil, diagnostic.Context(address, err)
		}
		step.Inputs = inputs
		if len(unresolved) > 0 {
			step.UnresolvedInputs = unresolved
			return step, nil
		}
	} else {
		inputs, err = evalConfigurationBody(n.Body, scope)
		if errors.Is(err, ErrEvalNotFound) {
			return step, nil
		}
		if err != nil {
			return nil, diagnostic.Context(address, err)
		}
		step.Inputs = inputs
	}
	lib, ok := e.librariesFor(n)[n.Alias]
	if !ok || lib.Configuration == nil {
		return nil, fmt.Errorf("%s: library %q declares no configuration",
			address, n.Alias)
	}
	decoded, err := e.decodeLibraryConfig(lib, inputs)
	if err != nil {
		return nil, diagnostic.Context(address, err)
	}
	rs.operation.storeInternalConfiguration(address, decoded)
	rs.operation.storeInternalConfigurationInput(address, inputs)
	return step, nil
}

func (e *Executor) planNode(ctx context.Context, rs *runState, n *Node) (*PlanStep, error) {
	if n.IsComposite() {
		return e.planComposite(rs, n)
	}
	switch n.Category() {
	case NodeResource, NodeAction, NodeDataSource:
		scope, err := e.enclosingScope(rs, n.Address)
		if err != nil {
			return nil, err
		}
		return e.planOneInstance(ctx, rs, n, scope, n.Address)
	case NodeOutput:
		return &PlanStep{Address: n.Address, Kind: n.Category(), Decision: DecisionEval}, nil
	case NodeLibraryConfig:
		return e.planConfigNode(rs, n, n.Address)
	default:
		return nil, fmt.Errorf("unknown node kind %q", n.Category())
	}
}

// checkStepConstraints validates a leaf node's evaluated args against its
// Go type's constraints, returning one error per violation.
// Rules can use known fields and collection lengths even when parts of
// an input are pending. A missing optional argument evaluates to null.
func (e *Executor) checkStepConstraints(
	rs *runState, step *PlanStep, inputs map[string]any,
) []error {
	if step.Composite {
		return nil
	}
	switch step.Kind {
	case NodeResource, NodeDataSource, NodeAction:
	default:
		return nil
	}
	tmpl := declarationAddress(step.Address)
	alias, typeName, ok := stepBindingParts(step)
	if !ok {
		return nil
	}
	lib, ok := e.librariesForAddress(rs, tmpl)[alias]
	if !ok || lib == nil {
		return nil
	}
	specs := lib.Constraints[string(step.Kind)+"."+typeName]
	if len(specs) == 0 {
		return nil
	}
	entries, perr := lang.ParseSpecs(specs)
	eval := ConstraintEvaluator(EvalContext{Inputs: inputs, AssetCache: e.AssetCache})
	var out []error
	for _, er := range perr.Errors() {
		out = append(out, er)
	}
	for i, c := range entries {
		checked := lang.CheckPartialConstraintEntry(
			i, c, inputs, eval, lang.DisplayNodeRelative, IsPendingValue,
		)
		for _, er := range checked.Errors() {
			out = append(out, er)
		}
	}
	return out
}

// checkCompositeConstraints validates a composite boundary's own
// `constraints:` block, returning one error per violation prefixed with
// the boundary address. A composite's constraints are its input contract,
// checked the same way the factory checks its own: against the inputs
// alone. The boundary scope can contain partially resolved inputs.
func (e *Executor) checkCompositeConstraints(rs *runState, step *PlanStep) []error {
	if !step.Composite {
		return nil
	}
	node, ok := e.DAG.Nodes[declarationAddress(step.Address)]
	if !ok || !node.IsComposite() {
		return nil
	}
	scope, ok := rs.composites[step.Address]
	if !ok || scope == nil {
		return nil
	}
	var out []error
	for _, er := range checkCompositeConstraintValues(node, scope).Errors() {
		out = append(out, fmt.Errorf("%s: %v", step.Address, er))
	}
	return out
}

// planComposite plans the composite boundary. The call site args are
// evaluated against the boundary's enclosing scope (root for top-level
// boundaries, the outer composite's scope for nested ones) by
// constructing the composite scope; its Inputs are those evaluated args.
// The boundary itself does no CRUD: its decision is Eval and its
// outputs are computed at apply time after the internals run.
func (e *Executor) planComposite(rs *runState, n *Node) (*PlanStep, error) {
	scope, err := e.ensureCompositeScope(rs, n.Address)
	if err != nil {
		return nil, err
	}
	var prior *state.Entry
	if rs.prior != nil {
		prior = rs.priorEntry(n.Address)
	}
	var priorOut map[string]any
	if prior != nil {
		priorOut = prior.Outputs
	}
	step := newCompositePlanStep(n, n.Address, scope, priorOut)
	step.Binding = bindingForNode(n)
	return step, nil
}

func newCompositePlanStep(
	n *Node,
	address string,
	scope *EvalContext,
	priorOutputs map[string]any,
) *PlanStep {
	return &PlanStep{
		Address:          address,
		Kind:             n.Category(),
		Composite:        true,
		Decision:         DecisionEval,
		Inputs:           scope.Inputs,
		UnresolvedInputs: unresolvedInputRefs(scope.Inputs),
		PriorOutputs:     priorOutputs,
	}
}

// planOneAction plans a single action instance against the given scope
// and state address. Used both by the plain action path
// (scope == parent, addr == n.Address) and by the for-each path
// (scope has @each bound, addr has the `['<key>']` suffix).
func (e *Executor) planOneAction(
	rs *runState, n *Node, scope *EvalContext, addr string,
) (*PlanStep, error) {
	display, unresolved, err := planEvalBody(n.Body, scope)
	if err != nil {
		return nil, err
	}
	if err := e.prepareDesiredInputs(n, display, unresolved); err != nil {
		return nil, err
	}
	inputs := withoutPending(display, unresolved)
	trigger, err := ComputeTrigger(n, inputs, scope)
	if err != nil {
		return nil, err
	}

	var prior *state.Entry
	if rs.prior != nil {
		prior = rs.priorEntry(addr)
	}
	dec := DecisionRerun
	var priorOut map[string]any
	if prior != nil {
		priorOut = prior.Outputs
	}
	if !trigger.AlwaysRerun && prior != nil && prior.TriggerHash != "" &&
		prior.TriggerHash == trigger.Hash {
		dec = DecisionSkip
	}
	step := &PlanStep{
		Address:            addr,
		Kind:               n.Category(),
		Binding:            bindingForNode(n),
		Decision:           dec,
		Inputs:             display,
		UnresolvedInputs:   unresolved,
		PriorOutputs:       priorOut,
		TriggerHash:        trigger.Hash,
		regeneratesOutputs: dec == DecisionRerun,
		mayChangeOutputs:   dec == DecisionRerun,
	}
	if config, pending := e.pendingInternalConfig(rs, n, addr); pending {
		step.DeferredConfig = config
	}
	return step, nil
}

// pendingRead is the per-resource read job queued by planOneResource
// during Plan's serial walk. runPendingReads fans them out across
// workers; finalizePendingReads then sets each step's Decision and
// ObservedOutputs from the result.
type pendingRead struct {
	step             *PlanStep
	readRT           ResourceRegistration
	classifyRT       ResourceRegistration
	receiver         any
	alias            string
	readConfig       any
	desiredCfg       any
	prior            resourcePrior
	inputsSame       bool
	observed         map[string]any
	err              error
	fallbackBinding  *state.Binding
	fallbackRT       ResourceRegistration
	fallbackAlias    string
	fallbackObserved map[string]any
	fallbackErr      error
}

// planOneResource plans a single resource instance against the given
// scope and state address. Used both by the plain resource path
// (scope == parent, addr == n.Address) and by the for-each path
// (scope has @each bound, addr has the `['<key>']` suffix). When the
// resource has prior state, the Read is deferred onto rs.pendingReads
// for parallel execution; the returned step's Decision is left blank
// until finalizePendingReads runs.
func (e *Executor) planOneResource(
	rs *runState, n *Node, rt ResourceRegistration,
	scope *EvalContext, addr string,
) (*PlanStep, error) {
	display, unresolved, err := planEvalBody(n.Body, scope)
	if err != nil {
		return nil, err
	}
	if err := e.prepareDesiredInputs(n, display, unresolved); err != nil {
		return nil, err
	}
	var prior *state.Entry
	if rs.prior != nil {
		prior = rs.priorEntry(addr)
	}
	step := &PlanStep{
		Address:          addr,
		Kind:             n.Category(),
		Binding:          bindingForNode(n),
		Inputs:           display,
		UnresolvedInputs: unresolved,
	}
	if config, pending := e.pendingInternalConfig(rs, n, addr); pending {
		step.DeferredConfig = config
	} else {
		step.Configuration = e.configurationInputFor(rs, n, addr)
	}
	if prior == nil {
		step.Decision = DecisionCreate
		return step, nil
	}
	step.PriorConfiguration = cloneMap(prior.Configuration)
	inputs := withoutPending(display, unresolved)
	priorBinding := bindingFromEntry(prior)
	bindingChanged := !sameBinding(priorBinding, step.Binding)
	implementationChanged := bindingChanged &&
		!sameResourceImplementationKind(priorBinding, step.Binding)
	priorRT := rt
	priorAlias := n.Alias
	if implementationChanged {
		priorRT, priorAlias, err = e.resourceRegistrationForBinding(rs, addr, priorBinding)
		if err != nil {
			return nil, err
		}
		step.PriorBinding = priorBinding
	}
	migrated, err := migrateEntry(priorRT, priorAlias, prior.SchemaVersion,
		MigrationState{Inputs: prior.Inputs, Outputs: prior.Outputs})
	if err != nil {
		return nil, err
	}
	// Overlay the type's current declared defaults onto the prior inputs so
	// a field given a default since the prior was written is compared as
	// that default rather than as absent. Without this, the addition reads
	// as a change and forces a vacuous update on every existing instance.
	// Copy first: with no schema bump the migrated inputs alias the prior
	// snapshot's own map.
	priorInputs := cloneMap(migrated.Inputs)
	if priorInputs == nil {
		priorInputs = map[string]any{}
	}
	if !implementationChanged {
		if err := e.applyInputDefaults(n, priorInputs, nil); err != nil {
			return nil, err
		}
	}
	step.PriorOutputs = migrated.Outputs
	step.PriorInputs = priorInputs
	probe := rt.NewReceiver()
	if err := e.decodeInputs(probe, inputs); err != nil {
		return nil, err
	}
	inputsSame := false
	if implementationChanged {
		step.ReplacementReasons = []string{"binding"}
	} else {
		inputsSame, err = e.sameResourceInputs(rt, probe, priorInputs, unresolved)
		if err != nil {
			return nil, err
		}
	}
	configAddr, configPending := e.pendingInternalConfig(rs, n, addr)
	if !implementationChanged {
		step.PendingReplacementReasons = rt.PendingReplacementReasons(unresolved, configPending)
	}
	if configPending && !implementationChanged {
		resolvedPrior, err := e.resolveResourcePrior(resourcePrior{
			Inputs:        priorInputs,
			Outputs:       migrated.Outputs,
			Observed:      migrated.Outputs,
			Configuration: prior.Configuration,
		})
		if err != nil {
			return nil, err
		}
		reasons, err := rt.KnownReplacementReasons(
			probe,
			e.configFor(rs, n, addr),
			resolvedPrior,
			unresolved,
			true,
		)
		if err != nil {
			return nil, err
		}
		step.ReplacementReasons = append(step.ReplacementReasons, reasons...)
	}
	slices.Sort(step.ReplacementReasons)
	step.ReplacementReasons = slices.Compact(step.ReplacementReasons)
	step.mayChangeOutputs = implementationChanged || !inputsSame || len(unresolved) > 0
	step.regeneratesOutputs = len(step.ReplacementReasons) > 0 ||
		len(step.PendingReplacementReasons) > 0
	// A pending configuration defers observation and its possible decisions to apply.
	if configPending {
		step.DeferredConfig = configAddr
		setResourceDecision(step, inputsSame)
		return step, nil
	}
	readConfig := e.configFor(rs, n, addr)
	if implementationChanged {
		readConfig, err = e.configForStateAddress(rs, addr, priorAlias)
		if err != nil {
			return nil, err
		}
	}
	rs.pendingReads = append(rs.pendingReads, &pendingRead{
		step:       step,
		readRT:     priorRT,
		classifyRT: rt,
		receiver:   probe,
		alias:      priorAlias,
		readConfig: readConfig,
		desiredCfg: e.configFor(rs, n, addr),
		prior: resourcePrior{
			Inputs:        priorInputs,
			Outputs:       migrated.Outputs,
			Configuration: prior.Configuration,
		},
		inputsSame:      inputsSame,
		fallbackBinding: fallbackBinding(bindingChanged, implementationChanged, priorBinding),
	})
	return step, nil
}

func fallbackBinding(
	bindingChanged, implementationChanged bool,
	prior *state.Binding,
) *state.Binding {
	if !bindingChanged || implementationChanged {
		return nil
	}
	return cloneBinding(prior)
}

// runPendingReads runs every queued resource Read concurrently, up to
// effectiveParallelism. The result is stashed on each pendingRead so
// finalizePendingReads can pick between ErrNotFound (which maps to
// Create) and a real read failure (which propagates).
func (e *Executor) runPendingReads(ctx context.Context, rs *runState) error {
	if len(rs.pendingReads) == 0 {
		return nil
	}
	sem := make(chan struct{}, e.effectiveParallelism())
	var wg sync.WaitGroup
	for _, pr := range rs.pendingReads {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			pr.observed, pr.err = guard("reading this resource", true, func() (map[string]any, error) {
				return e.readObserved(
					ctx,
					pr.readRT,
					pr.alias,
					pr.readConfig,
					pr.prior,
				)
			})
			if !errors.Is(pr.err, ErrNotFound) || pr.fallbackBinding == nil {
				return
			}
			pr.fallbackRT, pr.fallbackAlias, pr.fallbackObserved, pr.fallbackErr =
				e.readPriorBinding(ctx, rs, pr)
		})
	}
	wg.Wait()
	return nil
}

func (e *Executor) readPriorBinding(
	ctx context.Context,
	rs *runState,
	pr *pendingRead,
) (ResourceRegistration, string, map[string]any, error) {
	rt, alias, err := e.resourceRegistrationForBinding(rs, pr.step.Address, pr.fallbackBinding)
	if err != nil {
		return nil, "", nil, priorBindingUnavailableError(pr.fallbackBinding, err)
	}
	config, err := e.configForStateAddress(rs, pr.step.Address, alias)
	if err != nil {
		return nil, "", nil, priorBindingUnavailableError(pr.fallbackBinding, err)
	}
	observed, err := e.readObserved(ctx, rt, alias, config, pr.prior)
	return rt, alias, observed, err
}

func priorBindingUnavailableError(binding *state.Binding, err error) error {
	return diagnostic.Context(fmt.Sprintf(
		"prior binding %s is needed after current binding read returned not found; "+
			"restore the import alias and library config or edit state manually",
		priorBindingLabel(binding),
	), err)
}

func priorBindingLabel(binding *state.Binding) string {
	if binding == nil {
		return "metadata"
	}
	parts := make([]string, 0, 3)
	if binding.Alias != "" {
		parts = append(parts, "import alias "+binding.Alias)
	}
	if binding.LibraryPath != "" {
		parts = append(parts, "library path "+binding.LibraryPath)
	}
	if binding.Export != "" {
		parts = append(parts, "kind "+binding.Export)
	}
	if len(parts) == 0 {
		return "metadata"
	}
	return strings.Join(parts, ", ")
}

// pendingReadBlocksNode reports whether a node depends directly on a
// resource whose plan-time Read has not finished. Independent reads stay
// grouped, while a dependent waits for the current observation before its
// inputs are evaluated.
func (e *Executor) pendingReadBlocksNode(rs *runState, node *Node) bool {
	if len(rs.pendingReads) == 0 || node == nil {
		return false
	}
	pending := make(map[string]struct{}, len(rs.pendingReads))
	for _, read := range rs.pendingReads {
		pending[declarationAddress(read.step.Address)] = struct{}{}
	}
	for _, dependency := range e.DAG.Edges[node.Address] {
		if _, ok := pending[declarationAddress(dependency)]; ok {
			return true
		}
	}
	return false
}

// finishPendingReads completes the current independent read group, decides
// each resource operation, and updates evaluation state before a dependent
// node is planned.
func (e *Executor) finishPendingReads(ctx context.Context, rs *runState) error {
	if len(rs.pendingReads) == 0 {
		return nil
	}
	reads := rs.pendingReads
	if err := e.runPendingReads(ctx, rs); err != nil {
		return err
	}
	if err := e.finalizePendingReads(rs); err != nil {
		return err
	}
	for _, read := range reads {
		if err := e.seedStepAttrs(rs, read.step); err != nil {
			return diagnostic.Context(read.step.Address, err)
		}
	}
	rs.pendingReads = nil
	return nil
}

// finalizePendingReads walks the queued reads in plan order and turns
// each (observed, err) pair into a step Decision: ErrNotFound becomes
// Create, any other error propagates, and a clean read picks between
// Replace, Update, and NoOp using the existing input-diff and
// drift-diff rules.
func (e *Executor) finalizePendingReads(rs *runState) error {
	for _, pr := range rs.pendingReads {
		if err := e.finalizeResourceRead(pr); err != nil {
			return diagnostic.Context(pr.step.Address, err)
		}
	}
	return nil
}

func (e *Executor) finalizeResourceRead(pr *pendingRead) error {
	if errors.Is(pr.err, ErrNotFound) && pr.fallbackBinding != nil {
		switch {
		case errors.Is(pr.fallbackErr, ErrNotFound):
			pr.step.Decision = DecisionCreate
			pr.step.ReplacementReasons = nil
			pr.step.regeneratesOutputs = true
			pr.step.mayChangeOutputs = true
			return nil
		case pr.fallbackErr != nil:
			return diagnostic.Context("prior read", pr.fallbackErr)
		default:
			pr.err = nil
			pr.readRT = pr.fallbackRT
			pr.alias = pr.fallbackAlias
			pr.observed = pr.fallbackObserved
			pr.step.PriorBinding = cloneBinding(pr.fallbackBinding)
			pr.step.ReplacementReasons = append(pr.step.ReplacementReasons, "binding")
		}
	}
	if errors.Is(pr.err, ErrNotFound) {
		pr.step.Decision = DecisionCreate
		pr.step.ReplacementReasons = nil
		pr.step.PendingReplacementReasons = nil
		pr.step.AllowedDecisions = nil
		pr.step.regeneratesOutputs = true
		pr.step.mayChangeOutputs = true
		return nil
	}
	if pr.err != nil {
		return diagnostic.Context("read", pr.err)
	}
	pr.step.ObservedOutputs = pr.observed
	expected, err := stableIDForObservation(
		pr.readRT,
		pr.prior.Inputs,
		pr.prior.Outputs,
		pr.observed,
	)
	if err != nil {
		return err
	}
	if pr.step.PriorBinding == nil {
		resolvedPrior, err := e.resolveResourcePrior(resourcePrior{
			Inputs:        pr.prior.Inputs,
			Outputs:       pr.prior.Outputs,
			Observed:      pr.observed,
			Configuration: pr.prior.Configuration,
		})
		if err != nil {
			return err
		}
		reasons, err := pr.classifyRT.KnownReplacementReasons(
			pr.receiver,
			pr.desiredCfg,
			resolvedPrior,
			pr.step.UnresolvedInputs,
			false,
		)
		if err != nil {
			return err
		}
		pr.step.ReplacementReasons = append(pr.step.ReplacementReasons, reasons...)
		slices.Sort(pr.step.ReplacementReasons)
		pr.step.ReplacementReasons = slices.Compact(pr.step.ReplacementReasons)
	}
	setResourceDecision(pr.step, pr.inputsSame)
	if pr.step.Decision == DecisionReplace {
		pr.step.ExpectedStableID = expected
	}
	return nil
}

func setResourceDecision(step *PlanStep, inputsSame bool) {
	changed := !inputsSame || step.Drift()
	step.Decision = DecisionNoOp
	if changed {
		step.Decision = DecisionUpdate
	}
	if len(step.ReplacementReasons) > 0 {
		step.Decision = DecisionReplace
	}
	if len(step.UnresolvedInputs) > 0 || step.DeferredConfig != "" {
		var allowed []Decision
		if step.DeferredConfig != "" {
			allowed = append(allowed, DecisionCreate)
		}
		if len(step.ReplacementReasons) == 0 {
			if !changed {
				allowed = append(allowed, DecisionNoOp)
			}
			allowed = append(allowed, DecisionUpdate)
			step.Decision = DecisionUpdate
		}
		if len(step.ReplacementReasons) > 0 || len(step.PendingReplacementReasons) > 0 {
			allowed = append(allowed, DecisionReplace)
			step.Decision = DecisionReplace
		}
		step.AllowedDecisions = allowed
	}
	step.mayChangeOutputs = step.Decision != DecisionNoOp
	step.regeneratesOutputs = step.Decision == DecisionReplace ||
		slices.Contains(step.AllowedDecisions, DecisionCreate)
}

// upgradeActionRerun walks plan steps in order and turns a Skip action
// into a Rerun when any of its references points to a step whose
// decision implies an upstream change. A reference made through a local
// counts: the local is followed to the upstream it reads. The walk runs
// after all reads have finalized, so every step's Decision is set; it
// updates the per-address index in place so a transitive Skip->Rerun
// chain picks up the upgrade from an earlier step.
func upgradeActionRerun(steps []*PlanStep, dag *DAG, sl *scopeLocals) {
	addressDecision := make(map[string]Decision, len(steps))
	for _, step := range steps {
		addressDecision[step.Address] = step.Decision
	}
	for _, step := range steps {
		if step.Kind != NodeAction || step.Decision != DecisionSkip {
			continue
		}
		node := dag.Nodes[declarationAddress(step.Address)]
		if node == nil {
			continue
		}
		for _, ref := range refsWithLocalsInScope(
			node.Body, sl.forScope(node.Composite), dag.Nodes, node.Composite,
		) {
			if isUpstreamChange(addressDecision[ref]) {
				step.Decision = DecisionRerun
				step.TriggerHash = ""
				addressDecision[step.Address] = DecisionRerun
				break
			}
		}
	}
}

// planOneData plans a single data source instance against the given
// scope and state address. A data source whose inputs all resolved is
// read here, during the plan, so everything downstream of it diffs a
// real value instead of a pending one; the result rides the step as
// ObservedOutputs and apply verifies the world still agrees. Inputs
// still waiting on an upstream node defer the read to apply, as
// before.
func (e *Executor) planOneData(
	ctx context.Context, rs *runState, n *Node, scope *EvalContext, addr string,
) (*PlanStep, error) {
	inputs, unresolved, err := planEvalBody(n.Body, scope)
	if err != nil {
		return nil, err
	}
	if err := e.prepareDesiredInputs(n, inputs, unresolved); err != nil {
		return nil, err
	}
	step := &PlanStep{
		Address:          addr,
		Kind:             n.Category(),
		Binding:          bindingForNode(n),
		Decision:         DecisionRead,
		Inputs:           inputs,
		UnresolvedInputs: unresolved,
	}
	configAddr, configPending := e.pendingInternalConfig(rs, n, addr)
	if configPending {
		step.DeferredConfig = configAddr
	}
	if len(unresolved) > 0 || e.dependsOnChange(rs, n) || configPending {
		return step, nil
	}
	if errs := e.checkStepConstraints(rs, step, inputs); len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	dt, err := e.dataRegistration(n)
	if err != nil {
		return nil, err
	}
	receiver := dt.NewReceiver()
	if err := e.decodeInputs(receiver, inputs); err != nil {
		return nil, err
	}
	result, err := dt.Read(ctx, receiver, e.configFor(rs, n, addr))
	if err != nil {
		blameLibrary(err, n.Alias)
		return nil, diagnostic.Context("read", err)
	}
	step.ObservedOutputs = mapify(result)
	return step, nil
}

// dependsOnChange reports whether the data source reads from a node
// with changes pending this plan: a create, an in-place update, a
// replace, or an action rerun. The read then defers to apply, the same
// way an unresolved input does, because the value it would observe only
// settles once that node has run; reading a node mid-change yields a
// stale plan the apply-time premise check would reject. A node merely
// read or left untouched is not pending, so a steady-state plan still
// reads its data sources and diffs real values. The reference set is
// the resolved DAG edges, which hold both body references and
// @depends-on targets, scoped through any composite call site; a target
// naming a composite covers every step inside it. The walk is
// topological, so each target is planned before the read asks.
func (e *Executor) dependsOnChange(rs *runState, n *Node) bool {
	for _, target := range e.DAG.Edges[n.Address] {
		for tmpl, steps := range rs.plannedByDeclaration {
			if tmpl != target && !strings.HasPrefix(tmpl, target+"/") {
				continue
			}
			if slices.ContainsFunc(steps, changesOutputs) {
				return true
			}
		}
	}
	return false
}

// changesOutputs reports whether a step's object will move once it
// runs, so a value read from it before apply may go stale: a create, an
// action rerun, or any in-place update or replace, both of which flag
// mayChangeOutputs.
func changesOutputs(s *PlanStep) bool {
	return s.Decision == DecisionCreate || s.Decision == DecisionRerun || s.mayChangeOutputs
}

// readObserved decodes inputs onto a fresh resource and asks the
// library what's in the cloud for it. It returns the result in the
// same canonical map state uses, or ErrNotFound when the resource is
// gone.
func readObserved(
	ctx context.Context,
	rt ResourceRegistration,
	alias string,
	cfg any,
	prior resourcePrior,
) (map[string]any, error) {
	receiver := rt.NewReceiver()
	if err := Decode(receiver, prior.Inputs); err != nil {
		return nil, err
	}
	result, err := rt.Read(ctx, receiver, cfg, prior)
	if err != nil {
		blameLibrary(err, alias)
		return nil, err
	}
	return mapify(result), nil
}

func (e *Executor) readObserved(
	ctx context.Context,
	rt ResourceRegistration,
	alias string,
	cfg any,
	prior resourcePrior,
) (map[string]any, error) {
	receiver := rt.NewReceiver()
	if err := e.decodeInputs(receiver, prior.Inputs); err != nil {
		return nil, err
	}
	resolvedPrior, err := e.resolveResourcePrior(prior)
	if err != nil {
		return nil, err
	}
	result, err := rt.Read(ctx, receiver, cfg, resolvedPrior)
	if err != nil {
		blameLibrary(err, alias)
		return nil, err
	}
	return mapify(result), nil
}
