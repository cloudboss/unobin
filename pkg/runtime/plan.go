package runtime

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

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

// planEvalBody evaluates a body field by field against the plan-time scope.
// Each field keeps its evaluated structure with a PendingValue at each
// unresolved position, and unresolved maps pending field names to display
// references.
func planEvalBody(body lang.Expr, ec *EvalContext) (map[string]any, map[string][]string, error) {
	value, err := evaluateBody(body, ec)
	if err != nil {
		return nil, nil, err
	}
	inputs, err := value.displayMap()
	if err != nil {
		return nil, nil, err
	}
	var unresolved map[string][]string
	for name, member := range value.members {
		if !member.hasPending() {
			continue
		}
		if unresolved == nil {
			unresolved = map[string][]string{}
		}
		unresolved[name] = pendingDisplayReferences(member)
	}
	return inputs, unresolved, nil
}

func partialValue(
	e lang.Expr,
	ec *EvalContext,
	locals map[string]lang.Expr,
) (any, []string, error) {
	scope := &EvalContext{}
	if ec != nil {
		*scope = *ec
	}
	if len(locals) > 0 && scope.locals == nil {
		scope.locals = newLocalScopeFromMap(locals)
	}
	value, err := evaluate(e, scope)
	if err != nil {
		return nil, nil, err
	}
	plain, err := value.display()
	if err != nil {
		return nil, nil, err
	}
	return plain, pendingDisplayReferences(value), nil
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
	Composite     bool `json:"composite,omitempty"`
	Nonpersistent bool `json:"nonpersistent,omitempty"`

	Decision         Decision            `json:"decision"`
	Inputs           map[string]any      `json:"inputs,omitempty"`
	Configuration    *state.Projection   `json:"configuration,omitempty"`
	UnresolvedInputs map[string][]string `json:"unresolved-inputs,omitempty"`

	// DeferredConfig names the library-config node whose pending evaluation
	// kept this node's read from running at plan. Apply reads the target when
	// configuration resolves, before selecting a permitted operation.
	DeferredConfig string `json:"deferred-config,omitempty"`

	// PriorInputs is the body the last apply evaluated, so the plan
	// can show a changed field as `old -> new` rather than the new value
	// alone. Nil for a create, where there is no prior to compare against.
	PriorInputs map[string]any `json:"prior-inputs,omitempty"`
	// PriorConfiguration is the durable configuration projection saved with the prior target.
	PriorConfiguration *state.Projection `json:"prior-configuration,omitempty"`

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

	// constraintInputs holds unredacted inputs for plan-time constraint
	// checks when step.Inputs contains redacted temporary placeholders.
	constraintInputs map[string]any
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
	if e.Destroy {
		if _, err := e.preparePriorConfigurations(
			ctx, rs, rs.prior, e.Inputs, true, collectPriorLeafResources(rs.prior),
		); err != nil {
			return nil, err
		}
	} else {
		if err := e.seedPriorInternalConfigurations(rs, rs.prior, e.Inputs); err != nil {
			return nil, err
		}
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
				constraintInputs := step.Inputs
				if step.constraintInputs != nil {
					constraintInputs = step.constraintInputs
				}
				for _, err := range e.checkStepConstraints(rs, step, constraintInputs) {
					constraintErrs = append(constraintErrs, fmt.Errorf("%s: %w", step.Address, err))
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
		var destroySteps []*PlanStep
		destroySet := map[string]bool{}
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
			step := &PlanStep{
				Address:            prior.Address,
				Kind:               kind,
				Binding:            bindingFromEntry(prior),
				Composite:          composite,
				Decision:           DecisionDestroy,
				Inputs:             prior.Inputs,
				PriorInputs:        prior.Inputs,
				PriorOutputs:       prior.Outputs,
				PriorConfiguration: prior.Configuration.Clone(),
				DependsOn:          prior.DependsOn,
				SensitiveInputs:    prior.SensitiveInputs,
				SensitiveOutputs:   prior.SensitiveOutputs,
			}
			destroySteps = append(destroySteps, step)
			destroySet[step.Address] = true
		}
		if len(destroySteps) > 0 {
			priorDeps := buildPriorDependencyMap(rs.prior)
			for _, step := range destroySteps {
				step.DependsOn = collapseDependsOn(step.Address, priorDeps, destroySet)
			}
			plan.Steps = append(plan.Steps, destroySteps...)
		}
	}
	if !e.Destroy {
		if destroyTargets := collectDestroyStepResources(rs.prior, plan.Steps); len(destroyTargets) > 0 {
			if _, err := e.preparePriorConfigurations(
				ctx, rs, rs.prior, e.Inputs, true, destroyTargets,
			); err != nil {
				return nil, err
			}
		}
	}
	if err := e.migrateDestroySteps(rs, plan.Steps); err != nil {
		return nil, err
	}
	if err := e.readDestroySteps(ctx, rs, plan.Steps); err != nil {
		return nil, err
	}
	return plan, nil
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
	lib, ok := e.librariesFor(n)[n.Alias]
	value, err := evaluateConfiguration(n.Body, scope, lib)
	if err != nil {
		return nil, diagnostic.Context(address, err)
	}
	if ok && lib != nil {
		if err := validateConfigurationNonpersistence(address, lib, value); err != nil {
			return nil, err
		}
	}
	proj, err := durableProjection(value)
	if err != nil {
		return nil, diagnostic.Context(address, err)
	}
	step.Configuration = &proj
	if value.kind == valueObject && !value.pendingDomain {
		inputs, unresolved, err := publicDisplayMap(value)
		if err != nil {
			return nil, diagnostic.Context(address, err)
		}
		step.Inputs = inputs
		if len(unresolved) > 0 {
			step.UnresolvedInputs = unresolved
			return step, nil
		}
	}
	if value.isPending() || value.hasPending() || len(valueEvalPrereqs(value)) > 0 {
		return step, nil
	}
	raw, err := value.ordinaryMap()
	if err != nil {
		return nil, diagnostic.Context(address, err)
	}
	if !ok || lib.Configuration == nil {
		return nil, fmt.Errorf("%s: library %q declares no configuration",
			address, n.Alias)
	}
	decoded, err := e.decodeLibraryConfig(lib, raw)
	if err != nil {
		return nil, diagnostic.Context(address, err)
	}
	rs.operation.storeInternalConfiguration(address, decoded)
	rs.operation.storeInternalConfigurationInput(address, value)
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
		val, err := evaluate(n.Body, rs.eval)
		if err != nil {
			if !errors.Is(err, ErrEvalNotFound) {
				return nil, diagnostic.Context(n.Address, err)
			}
		} else if err := rejectTemporaryValue(n.Address, val); err != nil {
			return nil, err
		}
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
		out = append(out, fmt.Errorf("%s: %w", step.Address, er))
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
	step, err := e.newCompositePlanStep(rs, n, n.Address, scope, priorOut)
	if err != nil {
		return nil, err
	}
	return step, nil
}

func (e *Executor) newCompositePlanStep(
	rs *runState,
	n *Node,
	address string,
	scope *EvalContext,
	priorOutputs map[string]any,
) (*PlanStep, error) {
	inputs := scope.Inputs
	unresolved := unresolvedInputRefs(scope.Inputs)
	displaySource := scope.callerInputValue
	if displaySource == nil {
		displaySource = scope.inputValue
	}
	if displaySource != nil && displaySource.kind != valueNull {
		var err error
		inputs, unresolved, err = publicDisplayMap(displaySource)
		if err != nil {
			return nil, err
		}
	}
	return &PlanStep{
		Address:          address,
		Kind:             n.Category(),
		Binding:          bindingForNode(n),
		Composite:        true,
		Nonpersistent:    isNonpersistentDataNode(e.DAG, n),
		Decision:         DecisionEval,
		Inputs:           inputs,
		UnresolvedInputs: unresolved,
		PriorOutputs:     priorOutputs,
		mayChangeOutputs: e.compositeHasUpstreamChange(rs, address),
	}, nil
}

func (e *Executor) compositeHasUpstreamChange(rs *runState, address string) bool {
	if rs == nil {
		return false
	}
	prefix := address + "/"
	for _, steps := range rs.plannedByDeclaration {
		for _, step := range steps {
			if !strings.HasPrefix(step.Address, prefix) {
				continue
			}
			if isUpstreamChange(step.Decision) || step.mayChangeOutputs {
				return true
			}
		}
	}
	return false
}

// planOneAction plans a single action instance against the given scope
// and state address. Used both by the plain action path
// (scope == parent, addr == n.Address) and by the for-each path
// (scope has @each bound, addr has the `['<key>']` suffix).
func (e *Executor) planOneAction(
	rs *runState, n *Node, scope *EvalContext, addr string,
) (*PlanStep, error) {
	bodyVal, err := evaluateBody(n.Body, scope)
	if err != nil {
		return nil, err
	}
	if err := rejectTemporaryValue(addr, bodyVal); err != nil {
		return nil, err
	}
	display, unresolved, err := publicDisplayMap(bodyVal)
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
	triggerHash := trigger.Hash
	if !trigger.AlwaysRerun && prior != nil && prior.TriggerHash != "" &&
		prior.TriggerHash == trigger.Hash {
		dec = DecisionSkip
	}
	if dec == DecisionSkip && e.actionHasUpstreamChange(rs, n, addr) {
		dec = DecisionRerun
		triggerHash = ""
	}
	step := &PlanStep{
		Address:            addr,
		Kind:               n.Category(),
		Binding:            bindingForNode(n),
		Decision:           dec,
		Inputs:             display,
		UnresolvedInputs:   unresolved,
		PriorOutputs:       priorOut,
		TriggerHash:        triggerHash,
		regeneratesOutputs: dec == DecisionRerun,
		mayChangeOutputs:   dec == DecisionRerun,
	}
	if config, pending := e.pendingInternalConfig(rs, n, addr); pending {
		step.DeferredConfig = config
	} else {
		configuration, err := e.configurationProjectionFor(rs, n, addr)
		if err != nil {
			return nil, err
		}
		step.Configuration = configuration
	}
	return step, nil
}

func (e *Executor) actionHasUpstreamChange(rs *runState, n *Node, addr string) bool {
	if rs == nil || e.DAG == nil {
		return false
	}
	sl := newScopeLocals(e.rootLocalExprs(), e.DAG.Nodes)
	refs := refsWithLocalsInScope(n.Body, sl.forScope(n.Composite), e.DAG.Nodes, n.Composite)
	actionKeys := keyPath(addr)
	for _, ref := range refs {
		for _, step := range rs.plannedByDeclaration[ref] {
			if !keyPathsAgree(actionKeys, keyPath(step.Address)) {
				continue
			}
			if isUpstreamChange(step.Decision) || step.mayChangeOutputs {
				return true
			}
		}
	}
	return false
}

// upgradeActionRerun walks plan steps in order and turns a Skip action
// into a Rerun when any of its references points to a step whose
// decision implies an upstream change. A reference made through a local
// counts: the local is followed to the upstream it reads. Changes inside
// composite boundaries propagate to enclosing composites, and for-each
// instances propagate to their declaration address.
func upgradeActionRerun(steps []*PlanStep, dag *DAG, sl *scopeLocals) {
	changed := make(map[string]bool, len(steps))
	markChanged := func(addr string) {
		changed[addr] = true
		changed[declarationAddress(addr)] = true
		for parent := DirectParent(addr); parent != ""; parent = DirectParent(parent) {
			changed[parent] = true
			changed[declarationAddress(parent)] = true
		}
	}
	for _, step := range steps {
		if isUpstreamChange(step.Decision) || step.mayChangeOutputs {
			markChanged(step.Address)
		}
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
			if changed[ref] {
				step.Decision = DecisionRerun
				step.TriggerHash = ""
				step.regeneratesOutputs = true
				step.mayChangeOutputs = true
				markChanged(step.Address)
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
	nonpersistent := isNonpersistentDataNode(e.DAG, n)
	bodyVal, err := evaluateBody(n.Body, scope)
	if err != nil {
		return nil, err
	}
	if !nonpersistent {
		if err := rejectTemporaryValue(addr, bodyVal); err != nil {
			return nil, err
		}
	}
	inputs, unresolved, err := publicDisplayMap(bodyVal)
	if err != nil {
		return nil, err
	}
	if !nonpersistent {
		if err := e.prepareDesiredInputs(n, inputs, unresolved); err != nil {
			return nil, err
		}
	}
	var constraintInputs map[string]any
	if nonpersistent {
		if plain, err := bodyVal.display(); err == nil {
			if m, ok := plain.(map[string]any); ok {
				constraintInputs = m
				if err := e.prepareDesiredInputs(n, constraintInputs, unresolved); err != nil {
					return nil, err
				}
			}
		}
	}
	step := &PlanStep{
		Address:          addr,
		Kind:             n.Category(),
		Binding:          bindingForNode(n),
		Nonpersistent:    nonpersistent,
		Decision:         DecisionRead,
		Inputs:           inputs,
		UnresolvedInputs: unresolved,
		constraintInputs: constraintInputs,
	}
	configAddr, configPending := e.pendingInternalConfig(rs, n, addr)
	if configPending {
		step.DeferredConfig = configAddr
	} else {
		configuration, err := e.configurationProjectionFor(rs, n, addr)
		if err != nil {
			return nil, err
		}
		step.Configuration = configuration
	}
	if len(unresolved) > 0 || bodyVal.hasPending() || len(valueEvalPrereqs(bodyVal)) > 0 ||
		e.dependsOnChange(rs, n) || configPending {
		return step, nil
	}
	liveInputs := inputs
	if nonpersistent {
		liveInputs, err = bodyVal.ordinaryMap()
		if err != nil {
			return nil, err
		}
		if err := e.prepareDesiredInputs(n, liveInputs, nil); err != nil {
			return nil, err
		}
	}
	if errs := e.checkStepConstraints(rs, step, liveInputs); len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	dt, err := e.dataRegistration(n)
	if err != nil {
		return nil, err
	}
	receiver, err := newReceiverGuarded(dt)
	if err != nil {
		return nil, err
	}
	if err := e.decodeInputs(receiver, liveInputs); err != nil {
		return nil, err
	}
	cfgVal := e.configFor(rs, n, addr)
	key := acquisitionKey{address: addr, binding: bindingLabel(n), generation: 0}
	outVal, err := rs.operation.acquire(
		ctx, key, func(acqCtx context.Context) (*evaluatedValue, error) {
			result, err := dt.Read(acqCtx, receiver, cfgVal)
			if err != nil {
				blameLibrary(err, n.Alias)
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
		return nil, err
	}
	if nonpersistent {
		origin := lookupOrigin{address: addr, binding: bindingLabel(n), generation: 0}
		if rs.unsavedDataValues == nil {
			rs.unsavedDataValues = map[string]*evaluatedValue{}
		}
		rs.unsavedDataValues[addr] = mergeEvaluatedAttrs(bodyVal, outVal).withOrigins(origin)
		return step, nil
	}
	observed, err := outVal.ordinaryMap()
	if err != nil {
		return nil, err
	}
	step.ObservedOutputs = observed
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
