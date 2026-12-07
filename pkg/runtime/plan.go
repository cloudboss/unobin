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
	priorConfig, err := step.PriorConfiguration.PublicMap()
	if err != nil {
		return false, err
	}
	prior := resourcePrior{
		Inputs:        step.PriorInputs,
		Outputs:       step.PriorOutputs,
		Configuration: priorConfig,
	}
	observed, err := e.readObserved(ctx, rt, alias, cfg, prior)
	if errors.Is(err, ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	expected, err := e.stableIDForObservation(rt, prior.Inputs, prior.Outputs, observed)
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
		category := Category(ent.Category)
		if category != NodeAction && category != NodeResource {
			continue
		}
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
		if err := seedScopeValue(scope, category, tmpl, instKey, ent.Outputs); err != nil {
			return err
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
	if step.Nonpersistent {
		if unsaved, ok := rs.unsavedDataValues[step.Address]; ok {
			return seedScopeValue(scope, step.Kind, tmpl, instKey, unsaved)
		}
		return nil
	}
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
	return seedScopeValue(scope, step.Kind, tmpl, instKey, attrs)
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
	decls := compositeOutputs(node)
	if len(decls) == 0 {
		return nil
	}
	outputs, err := evaluateCompositeOutputDecls(decls, scope)
	if err != nil {
		return err
	}
	nonpersistent := isNonpersistentDataNode(e.DAG, node)
	if !nonpersistent {
		if err := rejectTemporaryValue(step.Address, outputs); err != nil {
			return err
		}
	} else {
		outputs = outputs.withOrigins(lookupOrigin{
			address: step.Address, binding: bindingLabel(node),
		})
	}
	parent, err := e.enclosingScope(rs, step.Address)
	if err != nil {
		return err
	}
	tmpl, instKey := splitInstanceAddress(step.Address)
	return seedScopeValue(parent, node.Category(), tmpl, instKey, outputs)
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

func seedAddress(target map[string]any, addr string, value any) {
	path, ok := addressValuePath(addr)
	if !ok {
		return
	}
	seedPath(target, path, value)
}

func seedAddressInstance(target map[string]any, addr, key string, value any) {
	path, ok := addressValuePath(addr)
	if !ok {
		return
	}
	seedPathInstance(target, path, key, value)
}

func seedPath(target map[string]any, path []string, value any) {
	if len(path) == 0 {
		return
	}
	m := target
	for _, part := range path[:len(path)-1] {
		m = getOrCreate(m, part)
	}
	m[path[len(path)-1]] = value
}

func seedPathInstance(target map[string]any, path []string, key string, value any) {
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
		if val, err := evaluate(n.Body, rs.eval); err == nil {
			if err := rejectTemporaryValue(n.Address, val); err != nil {
				return nil, err
			}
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
		configuration, err := e.configurationProjectionFor(rs, n, addr)
		if err != nil {
			return nil, err
		}
		step.Configuration = configuration
	}
	if prior == nil {
		step.Decision = DecisionCreate
		return step, nil
	}
	step.PriorConfiguration = prior.Configuration.Clone()
	priorConfig, err := prior.Configuration.PublicMap()
	if err != nil {
		return nil, err
	}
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
	probe, err := newReceiverGuarded(rt)
	if err != nil {
		return nil, err
	}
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
			Configuration: priorConfig,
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
			if _, prepErr := e.preparePriorConfigurations(
				rs.operation.ctx, rs, rs.prior, e.Inputs, true, []*state.Entry{prior},
			); prepErr != nil {
				return nil, prepErr
			}
			readConfig, err = e.configForStateAddress(rs, addr, priorAlias)
			if err != nil {
				return nil, err
			}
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
			Configuration: priorConfig,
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
			pr.step.PendingReplacementReasons = nil
			pr.step.AllowedDecisions = nil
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
	expected, err := e.stableIDForObservation(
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
	receiver, err := newReceiverGuarded(rt)
	if err != nil {
		blameLibrary(err, alias)
		return nil, err
	}
	if err := Decode(receiver, prior.Inputs); err != nil {
		return nil, err
	}
	result, err := rt.Read(ctx, receiver, cfg, prior)
	if err != nil {
		blameLibrary(err, alias)
		return nil, err
	}
	return mapify(result)
}

func (e *Executor) readObserved(
	ctx context.Context,
	rt ResourceRegistration,
	alias string,
	cfg any,
	prior resourcePrior,
) (map[string]any, error) {
	receiver, err := newReceiverGuarded(rt)
	if err != nil {
		blameLibrary(err, alias)
		return nil, err
	}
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
	return mapify(result)
}
