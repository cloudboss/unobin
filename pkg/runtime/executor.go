package runtime

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cloudboss/unobin/pkg/asset"
	"github.com/cloudboss/unobin/pkg/diagnostic"
	"github.com/cloudboss/unobin/pkg/encoding/ub"
	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
	"github.com/cloudboss/unobin/pkg/sdk/state"
	"github.com/cloudboss/unobin/pkg/stateref"
)

// ErrInstanceGone is returned by ensureCompositeScope when a per-
// instance composite scope is requested for a key that the boundary's
// `@for-each` iterable no longer yields. Plan-time seeding of prior
// state treats this as a signal to skip rather than fail; orphan
// destroy steps for the missing instance still emit through the
// usual orphan path.
var ErrInstanceGone = errors.New("instance no longer in iterable")

// DefaultParallelism is the in-flight cap used when no explicit
// value is given on the Executor or in the plan file.
const DefaultParallelism = 10

// Executor owns the parsed DAG, imported libraries, caller inputs,
// and state backend. It exposes three lifecycle methods: Plan
// computes a PlanStep slice against prior state without running
// any CRUD, ApplyPlan executes a previously computed plan, and
// Refresh reads each prior-state resource and writes back observed
// outputs. Store and Stack must always be set.
type Executor struct {
	DAG       *DAG
	Libraries map[string]*Library
	Inputs    map[string]any

	AssetCatalog   *asset.Catalog
	AssetCache     *asset.Cache
	RootAssetSetID string

	// SyntaxSource is the typed factory body for grammar-first callers.
	SyntaxSource *syntax.FactoryBody

	Store   state.Backend
	Factory state.FactoryInfo

	// Parallelism limits concurrent reads during planning and concurrent
	// steps during apply. A nonpositive value selects DefaultParallelism.
	Parallelism int

	// Destroy makes Plan compute a teardown: every resource in prior
	// state is planned for destroy and no outputs are evaluated. The
	// source is still parsed and its configurations still resolve, so
	// the deletes use the right credentials.
	Destroy bool

	// Drain, when non-nil, lets the caller ask the scheduler to stop
	// dispatching new steps without canceling the apply context. The
	// runner closes this channel on SIGINT so in-flight CRUD calls
	// finish and their state writes commit; SIGTERM cancels the
	// context directly. A nil channel disables the drain signal.
	Drain <-chan struct{}

	// Events, when non-nil, receives one ApplyEvent per step stage
	// during ApplyPlan: start when the scheduler hands the step to a
	// worker, done or fail when the worker returns. The caller owns
	// the channel and is responsible for sizing the buffer and
	// closing it after ApplyPlan returns. A nil channel disables
	// event emission.
	Events chan<- ApplyEvent

	// PlanEvents, when non-nil, receives one PlanEvent per stage for
	// state loading, resource refreshes, and data-source reads during
	// Plan and Refresh. The caller owns the channel and closes it after
	// Plan or Refresh returns.
	PlanEvents chan<- PlanEvent

	persistTimeout time.Duration
	unlockTimeout  time.Duration
}

func (e *Executor) effectiveParallelism() int {
	if e.Parallelism > 0 {
		return e.Parallelism
	}
	return DefaultParallelism
}

func (e *Executor) effectivePersistTimeout() time.Duration {
	if e.persistTimeout > 0 {
		return e.persistTimeout
	}
	return defaultStatePersistTimeout
}

func (e *Executor) effectiveUnlockTimeout() time.Duration {
	if e.unlockTimeout > 0 {
		return e.unlockTimeout
	}
	return defaultStateUnlockTimeout
}

func (e *Executor) configurationAddress(address, alias string) (string, bool) {
	owner := DirectParent(address)
	config := libraryConfigNodeAddress(owner, alias)
	if e.DAG == nil {
		return config, false
	}
	_, found := libraryConfigNode(e.DAG.Nodes, declarationAddress(owner), alias)
	return config, found
}

// Pending configs prevent reads from using incomplete connection settings.
func (e *Executor) pendingInternalConfig(rs *runState, n *Node, address string) (string, bool) {
	addr, ok := e.configurationAddress(address, n.Alias)
	if !ok {
		return "", false
	}
	if _, done := rs.operation.internalConfiguration(addr); done {
		return "", false
	}
	return addr, true
}

// configFor returns the decoded config to pass to a CRUD call on the given
// node. A configured alias reads from its evaluated library-config node; an
// unconfigured alias uses nil for libraries without config or a decoded empty
// config for empty config schemas.
func (e *Executor) configFor(rs *runState, n *Node, address string) any {
	if addr, ok := e.configurationAddress(address, n.Alias); ok {
		value, _ := rs.operation.internalConfiguration(addr)
		return value
	}
	return emptyDecodedConfig(e.librariesFor(n)[n.Alias])
}

func (e *Executor) configurationProjectionFor(
	rs *runState, n *Node, address string,
) (*state.Projection, error) {
	if addr, ok := e.configurationAddress(address, n.Alias); ok {
		value, ok := rs.operation.internalConfigurationInput(addr)
		if !ok || value == nil {
			return nil, fmt.Errorf("library config %s has not been evaluated", addr)
		}
		proj, err := durableProjection(value)
		if err != nil {
			return nil, err
		}
		return &proj, nil
	}
	value, err := mapify(emptyDecodedConfig(e.librariesFor(n)[n.Alias]))
	if err != nil {
		return nil, fmt.Errorf("configuration: %w", err)
	}
	return state.ProjectPublicMap(value)
}

func compareConfigurationProjections(planned, actual *state.Projection) error {
	empty := func(p *state.Projection) bool {
		return p == nil || (p.Kind == state.ProjectionObject && len(p.Members) == 0)
	}
	if empty(planned) && empty(actual) {
		return nil
	}
	left := state.Projection{Kind: state.ProjectionObject, Members: map[string]state.Projection{}}
	if planned != nil {
		left = *planned
	}
	right := state.Projection{Kind: state.ProjectionObject, Members: map[string]state.Projection{}}
	if actual != nil {
		right = *actual
	}
	return state.CompareProjections(left, right)
}

func emptyDecodedConfig(lib *Library) any {
	if lib == nil || lib.Configuration == nil || !lib.Configuration.Empty() {
		return nil
	}
	decoded, err := decodeLibraryConfig(lib, map[string]any{})
	if err != nil {
		return nil
	}
	return decoded
}

func (e *Executor) priorTargetConfiguration(
	rs *runState, addr, alias string,
) (any, *state.Projection, error) {
	configAddr, declared := e.configurationAddress(addr, alias)
	// A desired config can finish while an orphan is being removed. Use
	// the same prior view for both the provider and the saved comparison.
	if value, ok := rs.operation.priorInternalConfiguration(configAddr); ok {
		if projection := rs.priorConfigProjections[configAddr]; projection != nil {
			return value, projection.Clone(), nil
		}
		return nil, nil, fmt.Errorf("library config %s has no projection", configAddr)
	}
	if declared || rs.operation.hasPriorConfigurationBinding(configAddr) {
		return nil, nil, fmt.Errorf("library config %s could not be evaluated", configAddr)
	}
	libs, err := e.priorLibrariesForAddress(rs, addr)
	if err != nil {
		return nil, nil, err
	}
	return emptyDecodedConfig(libs[alias]), nil, nil
}

func (e *Executor) configForStateAddress(rs *runState, addr, alias string) (any, error) {
	configAddr, declared := e.configurationAddress(addr, alias)
	if value, ok := rs.operation.internalConfiguration(configAddr); ok {
		return value, nil
	}
	if value, ok := rs.operation.priorInternalConfiguration(configAddr); ok {
		return value, nil
	}
	declared = declared || rs.operation.hasPriorConfigurationBinding(configAddr)
	if declared {
		return nil, fmt.Errorf("library config %s could not be evaluated", configAddr)
	}
	libs, err := e.priorLibrariesForAddress(rs, addr)
	if err != nil {
		return nil, err
	}
	return emptyDecodedConfig(libs[alias]), nil
}

// ExecResult is what the Executor produces: the outputs map, the
// Action and Data tables populated during the run, and the rev of the
// snapshot written (empty when no Store was configured).
type ExecResult struct {
	Outputs    map[string]any
	Actions    map[string]any
	Data       map[string]any
	WrittenRev string
}

type runState struct {
	operation     *operationContext
	eval          *EvalContext
	outputs       map[string]any
	prior         *state.Snapshot
	priorRevision string
	next          *state.Snapshot
	planning      bool
	applying      bool

	priorEntries  *snapshotEntries
	nextEntries   *snapshotEntries
	scopeSnapshot *snapshotEntries
	scopeChildren map[string][]*state.Entry

	// order is the DAG's topological order, computed once per run.
	// Plan's walk and per-instance composite expansion both follow it.
	order          []string
	compositeOrder *compositeOrder

	// composites holds one EvalContext per composite call site. Lazily
	// built when a node inside a composite first needs evaluation. Inputs
	// in each scope are the call site args; Resources, Data, Actions
	// hold sibling outputs as the internals complete.
	composites map[string]*EvalContext

	// Sibling keys reuse an iterable within one enclosing instance.
	forEachInstances map[string]map[string]evaluatedEntry

	// unsavedDataValues holds plan-time tagged values for nonpersistent data
	// sources so seedStepAttrs seeds them into scopes without saving outputs on
	// the PlanStep.
	unsavedDataValues map[string]*evaluatedValue

	// mutatedUpstreams tracks step addresses (instance and declaration form)
	// whose apply decision mutates state, advancing lookup generations.
	mutatedUpstreams   map[string]bool
	importedLegacyPlan bool

	preparedScopes         map[string]bool
	priorConfigProjections map[string]*state.Projection
	configErrors           map[string]error

	defaults          defaultLiterals
	constraintMu      sync.Mutex
	parsedConstraints map[string][]lang.ConstraintEntry

	pendingReads     []*pendingRead
	pendingReadDecls map[string]bool

	plannedAddresses    map[string]bool
	changingAddresses   map[string]bool
	changingDecls       map[string]bool
	changingDeclParents map[string]bool
	scopeLocals         *scopeLocals

	// dependsOn maps each persisted step address to the addresses of
	// the other entries it depends on, in instance form. ApplyPlan
	// computes it once before dispatch and each apply method copies the
	// relevant slice onto the state entry it writes. Destroy ordering
	// reverses these edges.
	dependsOn        map[string][]string
	appliedDecisions map[string]Decision

	// mu serializes mutation of eval, composites, next, and outputs.
	// persistMu serializes Store.Write / Store.SetCurrent without holding mu.
	mu               sync.Mutex
	persistMu        sync.Mutex
	nextVersion      uint64
	persistedVersion uint64
	lastPersistedRev string
	lastCheckpoint   *state.Snapshot
}

func (e *Executor) initRun(
	ctx context.Context, revision string, inputs map[string]any,
) (*runState, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	checked := map[*Library]bool{}
	check := func(lib *Library) error {
		if checked[lib] {
			return nil
		}
		checked[lib] = true
		return validateOpenObjectsAPI(lib)
	}
	for _, lib := range e.Libraries {
		if err := check(lib); err != nil {
			return nil, err
		}
	}
	for _, node := range e.DAG.Nodes {
		for _, lib := range e.librariesFor(node) {
			if err := check(lib); err != nil {
				return nil, err
			}
		}
	}
	order, err := e.DAG.TopologicalOrder()
	if err != nil {
		return nil, err
	}
	scope, err := e.newEvalScope(nil, inputs)
	if err != nil {
		return nil, err
	}
	rs := &runState{
		eval:              scope,
		order:             order,
		outputs:           make(map[string]any),
		composites:        make(map[string]*EvalContext),
		forEachInstances:  make(map[string]map[string]evaluatedEntry),
		unsavedDataValues: make(map[string]*evaluatedValue),
		next:              state.NewSnapshot(e.Factory, e.Store.Stack()),
	}
	if revision != "" {
		prior, err := state.ReadSnapshot(ctx, e.Store, revision)
		if err != nil {
			return nil, diagnostic.Context("snapshot "+revision, err)
		}
		rs.prior = prior
		rs.priorEntries = indexSnapshotEntries(prior)
	}
	rs.priorRevision = revision
	rs.operation = newOperationContext(ctx)
	rs.eval.operation = rs.operation
	rs.eval.view = "desired"
	return rs, nil
}

func (e *Executor) rootAssetSet() (*asset.Set, error) {
	return e.assetSet(e.RootAssetSetID)
}

func (e *Executor) assetSet(id string) (*asset.Set, error) {
	if id == "" {
		return nil, nil
	}
	if e.AssetCatalog == nil {
		return nil, fmt.Errorf("asset set %q: asset catalog is not configured", id)
	}
	set, ok := e.AssetCatalog.Set(id)
	if !ok {
		return nil, fmt.Errorf("asset set %q: not found in asset catalog", id)
	}
	return set, nil
}

// librariesFor resolves imports only in the node's enclosing body.
func (e *Executor) librariesFor(n *Node) map[string]*Library {
	return librariesForNode(e.DAG, e.Libraries, n)
}

func sameCompositeImplementation(a, b *state.Binding) bool {
	return sameBinding(a, b) || sameResourceImplementationKind(a, b)
}

func (rs *runState) savedCompositeBinding(addr string) (Category, *state.Binding, bool) {
	if rs == nil {
		return "", nil, false
	}
	if rs.scopeSnapshot != nil {
		if sc := rs.scopeSnapshot.snapshot.FindScope(addr); sc != nil {
			return Category(sc.Category), sc.Binding, true
		}
		if entry := rs.scopeSnapshot.find(addr); entry != nil && entry.Composite {
			return Category(entry.Category), entry.Binding, true
		}
		return "", nil, false
	}
	if rs.prior != nil {
		if sc := rs.prior.FindScope(addr); sc != nil {
			return Category(sc.Category), sc.Binding, true
		}
		var entry *state.Entry
		if rs.priorEntries != nil && rs.priorEntries.snapshot == rs.prior {
			entry = rs.priorEntries.find(addr)
		} else {
			entry = rs.prior.Find(addr)
		}
		if entry != nil && entry.Composite {
			return Category(entry.Category), entry.Binding, true
		}
	}
	return "", nil, false
}

// librariesForAddress uses the current enclosing body or its reconstructed
// prior-state imports. Only root addresses use the executor's root imports.
func (e *Executor) librariesForAddress(rs *runState, addr string) map[string]*Library {
	parent := DirectParent(addr)
	if parent == "" {
		return e.Libraries
	}
	if e.DAG != nil {
		if boundary := e.DAG.Nodes[declarationAddress(parent)]; boundary != nil {
			savedCategory, savedBinding, found := rs.savedCompositeBinding(parent)
			if !found || (boundary.IsComposite() && boundary.Category() == savedCategory &&
				sameCompositeImplementation(savedBinding, bindingForNode(boundary))) {
				return boundary.Libraries
			}
		}
	}
	if rs == nil || rs.operation == nil {
		return nil
	}
	return rs.operation.priorScopeLibraryMap(parent)
}

func (e *Executor) priorLibrariesForAddress(
	rs *runState, addr string,
) (map[string]*Library, error) {
	parent := DirectParent(addr)
	if parent == "" {
		return e.Libraries, nil
	}
	if rs != nil && rs.operation != nil {
		if libs := rs.operation.priorScopeLibraryMap(parent); libs != nil {
			return libs, nil
		}
	}
	if savedCategory, savedBinding, found := rs.savedCompositeBinding(parent); found {
		parentLibs, err := e.priorLibrariesForAddress(rs, parent)
		if err != nil {
			return nil, err
		}
		if e.DAG != nil {
			if boundary := e.DAG.Nodes[declarationAddress(parent)]; boundary != nil &&
				boundary.IsComposite() && boundary.Category() == savedCategory &&
				sameCompositeImplementation(savedBinding, bindingForNode(boundary)) {
				return boundary.Libraries, nil
			}
		}
		alias, export, ok := bindingParts(savedBinding)
		if !ok {
			return nil, fmt.Errorf("composite %s: missing binding", parent)
		}
		lib := parentLibs[alias]
		if lib == nil {
			return nil, fmt.Errorf("composite %s: library %q is not imported", parent, alias)
		}
		if lib.LibraryPath != savedBinding.LibraryPath {
			return nil, fmt.Errorf(
				"composite %s: library %q resolves to %q, expected %q",
				parent, alias, lib.LibraryPath, savedBinding.LibraryPath,
			)
		}
		composite := lib.Composite(savedCategory, export)
		if composite == nil || composite.SyntaxBody == nil {
			return nil, fmt.Errorf(
				"composite %s: library %s has no %s %q",
				parent, alias, savedCategory, export,
			)
		}
		return composite.Libraries, nil
	}
	if e.DAG != nil {
		if boundary := e.DAG.Nodes[declarationAddress(parent)]; boundary != nil {
			return boundary.Libraries, nil
		}
	}
	return nil, nil
}

// enclosingScope returns the scope enclosing a step or call-site
// address: the root scope for a top-level address, otherwise the
// composite scope named by everything before the last `/`. Deriving
// the parent from the address rather than from the node keeps
// `['key']` segments, so an address inside a `@for-each` composite
// resolves to its own instance's scope, not the template's.
func (e *Executor) enclosingScope(rs *runState, addr string) (*EvalContext, error) {
	parentAddr := DirectParent(addr)
	if parentAddr == "" {
		return rs.eval, nil
	}
	return e.ensureCompositeScope(rs, parentAddr)
}

func (e *Executor) ensureCompositeScope(rs *runState, callSite string) (*EvalContext, error) {
	if scope, ok := rs.composites[callSite]; ok {
		return scope, nil
	}
	parent, err := e.enclosingScope(rs, callSite)
	if err != nil {
		return nil, diagnostic.Context(
			fmt.Sprintf("composite %s: build parent scope", callSite), err,
		)
	}
	boundary, err := e.scopeBoundary(rs, callSite, parent)
	if err != nil {
		return nil, err
	}
	if rs.planning && rs.scopeSnapshot == nil {
		if _, err := priorEntryForPlan(rs, callSite, boundary); err != nil {
			return nil, err
		}
	}
	if rs.scopeSnapshot != nil {
		args, err := e.stateScopeInputs(rs, boundary, callSite, parent)
		if err != nil {
			return nil, diagnostic.Context(fmt.Sprintf("composite %s", callSite), err)
		}
		scope, err := e.newValueScope(boundary, args)
		if err != nil {
			return nil, err
		}
		scope.scopeAddress = callSite
		scope.operation = rs.operation
		scope.view = "prior"
		if err := seedScopeEntries(scope, rs.scopeChildren[callSite]); err != nil {
			return nil, err
		}
		rs.composites[callSite] = scope
		return scope, nil
	}
	setAddr, instKey := splitInstanceAddress(callSite)
	bodyScope := parent
	if boundary.ForEach != nil {
		instances, err := forEachInstancesFor(rs, setAddr, boundary.ForEach, parent)
		if err != nil {
			return nil, diagnostic.Context(
				fmt.Sprintf("composite %s: eval @for-each", callSite), err,
			)
		}
		entry, ok := instances[instKey]
		if !ok {
			return nil, diagnostic.Context(fmt.Sprintf("composite %s", callSite), ErrInstanceGone)
		}
		bodyScope = childScopeWithEach(parent, entry)
	}
	args, err := evaluateBody(boundary.Body, bodyScope)
	if err != nil {
		return nil, diagnostic.Context(
			fmt.Sprintf("composite %s: eval call args", callSite), err,
		)
	}
	if err := applyCompositeInputDefaults(boundary, args); err != nil {
		return nil, diagnostic.Context(fmt.Sprintf("composite %s", callSite), err)
	}
	if rs.applying {
		if _, err := args.ordinary(); err != nil {
			return nil, diagnostic.Context(
				fmt.Sprintf("composite %s: eval call args", callSite), err,
			)
		}
	}
	scope, err := e.newValueScope(boundary, args)
	if err != nil {
		return nil, diagnostic.Context(fmt.Sprintf("composite %s", callSite), err)
	}
	scope.scopeAddress = callSite
	scope.operation = rs.operation
	scope.view = "desired"
	if rs.applying {
		if err := checkCompositeConstraintValues(boundary, scope).Err(); err != nil {
			return nil, diagnostic.Context(callSite, err)
		}
	}
	rs.composites[callSite] = scope
	return scope, nil
}

// declarationAddress strips every `['key']` segment from addr to return
// the DAG-side address used to look the node up. Per-instance
// addresses inside a `@for-each` composite (`<x>['k']/<y>`) and
// leaf instance addresses (`<y>['k']`) both reduce to their
// template form.
func declarationAddress(addr string) string {
	declaration, _ := parseStepAddress(addr)
	return declaration
}

// DirectParent returns addr's parent state-ref segment path, or the
// empty string for a root segment. Unlike declarationAddress, DirectParent
// preserves `['key']` segments so the result names a per-instance
// composite call site when one is present.
func DirectParent(addr string) string {
	if parent, ok := entryParent(addr); ok {
		return parent
	}
	if i := strings.LastIndex(addr, "/"); i >= 0 {
		return addr[:i]
	}
	return ""
}

func (rs *runState) markNextDirty() uint64 {
	rs.nextVersion++
	return rs.nextVersion
}

func (rs *runState) indexStepChanges(step *PlanStep) {
	if rs == nil || step == nil {
		return
	}
	if isUpstreamChange(step.Decision) || step.mayChangeOutputs {
		if rs.changingAddresses == nil {
			rs.changingAddresses = map[string]bool{}
		}
		for addr := step.Address; addr != ""; addr = DirectParent(addr) {
			rs.changingAddresses[addr] = true
			rs.changingAddresses[declarationAddress(addr)] = true
		}
	}
	if changesOutputs(step) {
		if rs.changingDecls == nil {
			rs.changingDecls = map[string]bool{}
		}
		if rs.changingDeclParents == nil {
			rs.changingDeclParents = map[string]bool{}
		}
		decl := declarationAddress(step.Address)
		rs.changingDecls[decl] = true
		for parent := DirectParent(decl); parent != ""; parent = DirectParent(parent) {
			rs.changingDeclParents[parent] = true
		}
	}
}

func (rs *runState) canReuseCheckpoint() bool {
	prev, next := rs.lastCheckpoint, rs.next
	return prev != nil && prev.Stack == next.Stack && prev.Factory == next.Factory &&
		prev.FormatVersion == next.FormatVersion &&
		len(prev.Outputs) == 0 && len(next.Outputs) == 0 &&
		slices.Equal(prev.SensitiveOutputs, next.SensitiveOutputs) &&
		slices.Equal(prev.Entries, next.Entries) && slices.Equal(prev.Scopes, next.Scopes)
}

func (e *Executor) persist(ctx context.Context, rs *runState) (string, error) {
	rs.persistMu.Lock()
	defer rs.persistMu.Unlock()
	if rs.canReuseCheckpoint() {
		return rs.lastPersistedRev, nil
	}
	persistCtx, cancel := detachedTimeoutContext(ctx, e.effectivePersistTimeout())
	defer cancel()
	rs.next.GeneratedAt = time.Now().UTC()
	rev, err := e.Store.Write(persistCtx, rs.next)
	if err != nil {
		return "", err
	}
	if err := e.Store.SetCurrent(persistCtx, rev); err != nil {
		return "", err
	}
	rs.persistedVersion = rs.nextVersion
	rs.lastPersistedRev = rev
	rs.lastCheckpoint = nil
	return rev, nil
}

func (e *Executor) persistVersion(
	ctx context.Context, rs *runState, targetVersion uint64,
) (string, error) {
	rs.persistMu.Lock()
	defer rs.persistMu.Unlock()
	rs.mu.Lock()
	if rs.persistedVersion >= targetVersion {
		rev := rs.lastPersistedRev
		rs.mu.Unlock()
		return rev, nil
	}
	// Apply replaces whole entries and scopes. Copy the slices so concurrent
	// insertions and removals cannot change the revision being written.
	snap := *rs.next
	snap.Entries = slices.Clone(rs.next.Entries)
	snap.Scopes = slices.Clone(rs.next.Scopes)
	version := rs.nextVersion
	rs.mu.Unlock()

	persistCtx, cancel := detachedTimeoutContext(ctx, e.effectivePersistTimeout())
	defer cancel()
	snap.GeneratedAt = time.Now().UTC()
	rev, err := e.Store.Write(persistCtx, &snap)
	if err != nil {
		return "", err
	}
	if err := e.Store.SetCurrent(persistCtx, rev); err != nil {
		return "", err
	}
	rs.mu.Lock()
	if version > rs.persistedVersion {
		rs.persistedVersion = version
		rs.lastPersistedRev = rev
		rs.lastCheckpoint = &snap
	}
	rs.mu.Unlock()
	return rev, nil
}

func (e *Executor) prepareApplySnapshot(rs *runState) {
	if rs.prior == nil {
		return
	}
	rs.next = cloneSnapshot(rs.prior)
	rs.next.Factory = e.Factory
	rs.next.Stack = e.Store.Stack()
}

func cloneSnapshot(s *state.Snapshot) *state.Snapshot {
	out := state.NewSnapshot(s.Factory, s.Stack)
	out.ImportedFormatVersion = s.ImportedFormatVersion
	out.Outputs = cloneMap(s.Outputs)
	out.SensitiveOutputs = slices.Clone(s.SensitiveOutputs)
	if len(s.Scopes) > 0 {
		out.Scopes = make([]*state.Scope, 0, len(s.Scopes))
		for _, sc := range s.Scopes {
			out.Scopes = append(out.Scopes, cloneScope(sc))
		}
	}
	out.Entries = make([]*state.Entry, 0, len(s.Entries))
	for _, ent := range s.Entries {
		out.Entries = append(out.Entries, cloneEntry(ent))
	}
	return out
}

func cloneScope(sc *state.Scope) *state.Scope {
	if sc == nil {
		return nil
	}
	out := *sc
	out.Binding = cloneBinding(sc.Binding)
	out.Arguments = sc.Arguments.Clone()
	return &out
}

func cloneEntry(ent *state.Entry) *state.Entry {
	if ent == nil {
		return nil
	}
	out := *ent
	out.Binding = cloneBinding(ent.Binding)
	out.SensitiveInputs = append([]string(nil), ent.SensitiveInputs...)
	out.SensitiveOutputs = append([]string(nil), ent.SensitiveOutputs...)
	out.Inputs = cloneMap(ent.Inputs)
	out.Outputs = cloneMap(ent.Outputs)
	out.Configuration = ent.Configuration.Clone()
	out.DependsOn = append([]string(nil), ent.DependsOn...)
	return &out
}

func cloneMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = cloneValue(v)
	}
	return out
}

func cloneValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		return cloneMap(x)
	case []any:
		out := make([]any, len(x))
		for i, el := range x {
			out[i] = cloneValue(el)
		}
		return out
	case []byte:
		return slices.Clone(x)
	default:
		return v
	}
}

func pruneStateEntries(snap *state.Snapshot, steps []PlanStep) {
	keep := make(map[string]bool, len(steps))
	for _, step := range steps {
		if step.Decision == DecisionDestroy || step.Nonpersistent {
			continue
		}
		if step.Composite {
			keep[step.Address] = true
			continue
		}
		switch step.Kind {
		case NodeAction, NodeResource, NodeDataSource:
			keep[step.Address] = true
		}
	}
	priorDeps := BuildPriorDependencyMap(snap)
	out := snap.Entries[:0]
	for _, ent := range snap.Entries {
		if keep[ent.Address] {
			out = append(out, ent)
		}
	}
	snap.Entries = out
	CollapseSnapshotDependsOn(snap, priorDeps)
	PruneUnusedScopes(snap)
}

// PruneUnusedScopes drops scopes that no surviving snapshot entry references.
func PruneUnusedScopes(snap *state.Snapshot) {
	if snap == nil || len(snap.Scopes) == 0 {
		return
	}
	needed := map[string]bool{}
	for _, ent := range snap.Entries {
		if ent.Composite {
			needed[ent.Address] = true
		}
		for parent := DirectParent(ent.Address); parent != ""; parent = DirectParent(parent) {
			needed[parent] = true
		}
	}
	kept := snap.Scopes[:0]
	for _, sc := range snap.Scopes {
		if needed[sc.Address] {
			kept = append(kept, sc)
		}
	}
	if len(kept) == 0 {
		snap.Scopes = nil
		return
	}
	snap.Scopes = kept
}

func (e *Executor) ensureNextScopes(rs *runState, address string) error {
	var ancestors []string
	for parent := DirectParent(address); parent != ""; parent = DirectParent(parent) {
		ancestors = append(ancestors, parent)
	}
	for i := len(ancestors) - 1; i >= 0; i-- {
		scopeAddr := ancestors[i]
		if rs.next.FindScope(scopeAddr) != nil {
			continue
		}
		boundary := e.DAG.Nodes[declarationAddress(scopeAddr)]
		if boundary == nil {
			continue
		}
		scope := rs.composites[scopeAddr]
		if err := e.upsertNextScope(rs, boundary, scopeAddr, scope); err != nil {
			return err
		}
	}
	return nil
}

func (e *Executor) upsertNextScope(
	rs *runState, boundary *Node, address string, scope *EvalContext,
) error {
	var argsProj *state.Projection
	var err error
	if scope != nil && scope.inputValue != nil && scope.inputValue.kind != valueNull {
		proj, err := durableProjection(scope.inputValue)
		if err != nil {
			return err
		}
		argsProj = &proj
	} else if scope != nil && scope.Inputs != nil {
		argsProj, err = state.ProjectPublicMap(scope.Inputs)
		if err != nil {
			return err
		}
	}
	rs.next.UpsertScope(&state.Scope{
		Address:   address,
		Parent:    DirectParent(address),
		Category:  string(boundary.Category()),
		Binding:   bindingForNode(boundary),
		Arguments: argsProj,
	})
	return nil
}

// scopeMapForCategory returns the scope map a node's value belongs in,
// chosen by its kind so references read it back under the matching
// address root. An unset kind (the zero value, as in tests that build a
// boundary directly) falls back to resources.
func scopeMapForCategory(scope *EvalContext, kind Category) map[string]any {
	switch kind {
	case NodeDataSource:
		return scope.Data
	case NodeAction:
		return scope.Actions
	default:
		return scope.Resources
	}
}

// finalizeComposite closes a composite call site after its
// internals have finished. It reads the composite body's `outputs:`
// block against the per-instance scope (a non-for-each composite
// has one instance, addressed at the template address itself),
// exposes those outputs at the call site address in the boundary's
// enclosing scope so its parent can reach them, and writes one
// composite entry. instAddr is the address actually being
// finalized: equal to n.Address for a plain composite, with a
// trailing `['key']` for a `@for-each` instance. The scope's Inputs
// are the call site arguments evaluated for this instance.
func (e *Executor) finalizeComposite(
	rs *runState, n *Node, instAddr string,
	sensitiveInputs, sensitiveOutputs []string,
) error {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	scope, err := e.ensureCompositeScope(rs, instAddr)
	if err != nil {
		return err
	}
	nonpersistent := isNonpersistentDataNode(e.DAG, n)
	decls := compositeOutputs(n)
	var outputs map[string]any
	outputValue := objectEvaluatedValue(nil)
	if len(decls) > 0 {
		outputValue, err = evaluateCompositeOutputDecls(decls, scope)
		if err != nil {
			return err
		}
		if !nonpersistent {
			if err := rejectTemporaryValue(instAddr, outputValue); err != nil {
				return err
			}
			outputs, err = outputValue.ordinaryMap()
			if err != nil {
				return err
			}
		} else {
			if _, err := outputValue.ordinaryMap(); err != nil {
				return err
			}
		}
	}
	parent, err := e.enclosingScope(rs, instAddr)
	if err != nil {
		return err
	}
	_, instKey := splitInstanceAddress(instAddr)
	if nonpersistent {
		origin := lookupOrigin{address: instAddr, binding: bindingLabel(n)}
		outputValue = outputValue.withOrigins(origin)
		if err := seedScopeValue(parent, n.Category(), n.Address, instKey, outputValue); err != nil {
			return err
		}
		if rs.next.FindScope(instAddr) != nil {
			if err := e.upsertNextScope(rs, n, instAddr, scope); err != nil {
				return err
			}
		}
		return nil
	}
	if err := seedScopeValue(parent, n.Category(), n.Address, instKey, outputValue); err != nil {
		return err
	}
	if err := e.ensureNextScopes(rs, instAddr); err != nil {
		return err
	}
	if err := e.upsertNextScope(rs, n, instAddr, scope); err != nil {
		return err
	}
	rs.upsertNext(&state.Entry{
		Address:          instAddr,
		Composite:        true,
		Category:         string(n.Category()),
		Binding:          bindingForNode(n),
		Inputs:           scope.Inputs,
		Outputs:          outputs,
		SensitiveInputs:  sensitiveInputs,
		SensitiveOutputs: sensitiveOutputs,
		DependsOn:        rs.dependsOn[instAddr],
	})
	return nil
}

// Each iterable is cached by declaration within its enclosing instance.
func forEachInstancesFor(
	rs *runState, address string, expr lang.Expr, scope *EvalContext,
) (map[string]evaluatedEntry, error) {
	if instances, ok := rs.forEachInstances[address]; ok {
		return instances, nil
	}
	instances, err := evalForEach(expr, scope, rs.applying)
	if err != nil {
		return nil, err
	}
	if rs.forEachInstances == nil {
		rs.forEachInstances = map[string]map[string]evaluatedEntry{}
	}
	rs.forEachInstances[address] = instances
	return instances, nil
}

// evalForEach reduces a `@for-each:` expression to its key-value entries.
// Only a map with known keys iterates: each instance needs a stable key,
// which a list's positions cannot provide. Outside apply, map values may
// remain pending while keys are known.
func evalForEach(
	expr lang.Expr, scope *EvalContext, requireResolved bool,
) (map[string]evaluatedEntry, error) {
	value, err := evaluate(expr, scope)
	if err != nil {
		return nil, diagnostic.Context("@for-each", err)
	}
	if err := rejectTemporaryValue("@for-each", value); err != nil {
		return nil, err
	}
	if value.isPending() {
		return nil, diagnostic.Context(
			"@for-each", pendingError(value.pendingPrereqs, value.waitingContext),
		)
	}
	switch value.kind {
	case valueObject:
		if requireResolved {
			if _, err := value.ordinary(); err != nil {
				return nil, diagnostic.Context("@for-each", err)
			}
		}
		entries, err := value.entries()
		if err != nil {
			return nil, diagnostic.Context("@for-each", err)
		}
		out := make(map[string]evaluatedEntry, len(entries))
		for _, entry := range entries {
			key, _ := entry.key.scalar.(string)
			out[key] = entry
		}
		return out, nil
	case valueList:
		return nil, fmt.Errorf("@for-each: lists are not a valid iterable; use a map")
	}
	return nil, fmt.Errorf("@for-each: expected a map, got %s", evaluatedTypeMessage(value))
}

// childScopeWithEach returns a per-instance evaluation scope whose
// `@each.key` and `@each.value` bindings are set to the iteration's
// entry. The parent's Inputs, Resources, Data, Actions, and Libraries are
// shared by reference.
func childScopeWithEach(parent *EvalContext, entry evaluatedEntry) *EvalContext {
	child := *parent
	each := make(map[string]evaluatedEntry, len(parent.eachValues)+1)
	maps.Copy(each, parent.eachValues)
	each["@each"] = entry
	child.eachValues = each
	return &child
}

// instanceAddress appends a per-key suffix to a template address using
// the source-side `['<key>']` form so eval and state-lookup agree.
func instanceAddress(address, key string) string {
	if addr, ok := appendEntryKey(address, key); ok {
		return addr
	}
	return fmt.Sprintf("%s['%s']", address, key)
}

func sortedKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}

// sameInputs compares two input maps by their canonical JSON form so a
// state round trip, which renders integers as floats, doesn't show up as
// a change.
func sameInputs(a, b map[string]any) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	return evalEq(a, b)
}

func (e *Executor) sameResourceInputs(
	rt ResourceRegistration, receiver any, prior map[string]any, pending map[string][]string,
) (bool, error) {
	resolvedPrior, err := e.resolveAssetMap(prior)
	if err != nil {
		return false, diagnostic.Context("prior inputs", err)
	}
	return rt.KnownInputsEqual(receiver, resolvedPrior, pending)
}

func (e *Executor) resolveResourcePrior(prior resourcePrior) (resourcePrior, error) {
	inputs, err := e.resolveAssetMap(prior.Inputs)
	if err != nil {
		return resourcePrior{}, diagnostic.Context("prior inputs", err)
	}
	outputs, err := e.resolveAssetMap(prior.Outputs)
	if err != nil {
		return resourcePrior{}, diagnostic.Context("prior outputs", err)
	}
	observed, err := e.resolveAssetMap(prior.Observed)
	if err != nil {
		return resourcePrior{}, diagnostic.Context("observed outputs", err)
	}
	configuration, err := e.resolveAssetMap(prior.Configuration)
	if err != nil {
		return resourcePrior{}, diagnostic.Context("prior configuration", err)
	}
	return resourcePrior{
		Inputs:        inputs,
		Outputs:       outputs,
		Observed:      observed,
		Configuration: configuration,
	}, nil
}

func (e *Executor) stableIDForObservation(
	rt ResourceRegistration,
	inputs, recorded, observed map[string]any,
) (*string, error) {
	if !rt.HasStableID() {
		return nil, nil
	}
	resolvedInputs, err := e.resolveAssetMap(inputs)
	if err != nil {
		return nil, diagnostic.Context("resolve stable ID inputs", err)
	}
	resolvedRecorded, err := e.resolveAssetMap(recorded)
	if err != nil {
		return nil, diagnostic.Context("resolve recorded stable ID outputs", err)
	}
	resolvedObserved, err := e.resolveAssetMap(observed)
	if err != nil {
		return nil, diagnostic.Context("resolve observed stable ID outputs", err)
	}
	recordedID, err := rt.StableID(resolvedInputs, resolvedRecorded)
	if err != nil {
		return nil, diagnostic.Context("recorded stable ID", err)
	}
	observedID, err := rt.StableID(resolvedInputs, resolvedObserved)
	if err != nil {
		return nil, diagnostic.Context("observed stable ID", err)
	}
	if *recordedID != *observedID {
		return nil, fmt.Errorf(
			"stable ID changed from %q to %q",
			*recordedID,
			*observedID,
		)
	}
	return observedID, nil
}

func (e *Executor) verifyStableID(
	rt ResourceRegistration,
	inputs, outputs map[string]any,
	expected *string,
) error {
	if !rt.HasStableID() {
		return nil
	}
	resolvedInputs, err := e.resolveAssetMap(inputs)
	if err != nil {
		return diagnostic.Context("resolve stable ID inputs", err)
	}
	resolvedOutputs, err := e.resolveAssetMap(outputs)
	if err != nil {
		return diagnostic.Context("resolve stable ID outputs", err)
	}
	actual, err := rt.StableID(resolvedInputs, resolvedOutputs)
	if err != nil {
		return err
	}
	if expected != nil && *actual != *expected {
		return fmt.Errorf("stable ID changed from %q to %q", *expected, *actual)
	}
	return nil
}

func sameValue(a, b any) bool {
	return evalEq(a, b)
}

// parseAddress reads the inner-most legacy node segment of addr and
// splits it into its category, alias, export, and name. Only the final
// segment is parsed, so the node is read relative to its direct
// enclosing scope. A trailing `@for-each` instance key on that segment
// is ignored.
func parseAddress(addr string) (category Category, alias, export, name string, ok bool) {
	parts, ok := addressParts(addr)
	if !ok || len(parts) != 4 {
		return "", "", "", "", false
	}
	return Category(parts[0]), parts[1], parts[2], parts[3], true
}

func addressValuePath(addr string) ([]string, bool) {
	parts, ok := addressParts(addr)
	if !ok || len(parts) < 2 {
		return nil, false
	}
	return parts[1:], true
}

func addressParts(addr string) ([]string, bool) {
	if ref, err := stateref.ParseStateRef(addr); err == nil {
		segment := ref.Segments[len(ref.Segments)-1]
		return []string{string(segment.Category), segment.Name}, true
	}
	seg := addr
	if parent := DirectParent(addr); parent != "" {
		seg = strings.TrimPrefix(addr, parent+"/")
	}
	seg, _ = splitInstanceAddress(seg)
	parts := strings.Split(seg, ".")
	if len(parts) < 2 {
		return nil, false
	}
	return parts, true
}

func bindingForNode(n *Node) *state.Binding {
	if n == nil || n.Alias == "" || n.Export() == "" {
		return nil
	}
	return &state.Binding{Alias: n.Alias, LibraryPath: n.LibraryPath, Export: n.Export()}
}

func bindingFromEntry(ent *state.Entry) *state.Binding {
	if ent == nil || ent.Binding == nil {
		return nil
	}
	return cloneBinding(ent.Binding)
}

func cloneBinding(sel *state.Binding) *state.Binding {
	if sel == nil {
		return nil
	}
	return &state.Binding{Alias: sel.Alias, LibraryPath: sel.LibraryPath, Export: sel.Export}
}

func bindingParts(sel *state.Binding) (alias, typeName string, ok bool) {
	if sel == nil || sel.Alias == "" || sel.Export == "" {
		return "", "", false
	}
	return sel.Alias, sel.Export, true
}

func sameBinding(a, b *state.Binding) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Alias == b.Alias && a.LibraryPath == b.LibraryPath && a.Export == b.Export
}

func sameResourceImplementationKind(a, b *state.Binding) bool {
	if a == nil || b == nil {
		return false
	}
	if a.LibraryPath == "" || b.LibraryPath == "" {
		return false
	}
	return a.LibraryPath == b.LibraryPath && a.Export == b.Export
}

func entryBindingParts(ent *state.Entry) (alias, typeName string, ok bool) {
	if alias, typeName, ok := bindingParts(bindingFromEntry(ent)); ok {
		return alias, typeName, true
	}
	return "", "", false
}

func stepBindingParts(step *PlanStep) (alias, typeName string, ok bool) {
	if step == nil {
		return "", "", false
	}
	if alias, typeName, ok := bindingParts(step.Binding); ok {
		return alias, typeName, true
	}
	_, alias, typeName, _, ok = parseAddress(step.Address)
	return alias, typeName, ok
}

func stepBinding(step *PlanStep) *state.Binding {
	if step == nil {
		return nil
	}
	if _, _, ok := bindingParts(step.Binding); ok {
		return step.Binding
	}
	if _, alias, typeName, _, ok := parseAddress(step.Address); ok {
		return &state.Binding{Alias: alias, Export: typeName}
	}
	return nil
}

func (e *Executor) libraryForBinding(
	rs *runState,
	addr string,
	sel *state.Binding,
) (*Library, string, error) {
	alias, _, ok := bindingParts(sel)
	if !ok {
		return nil, "", fmt.Errorf("missing binding for %q", addr)
	}
	libs, err := e.priorLibrariesForAddress(rs, addr)
	if err != nil {
		return nil, "", err
	}
	lib, ok := libs[alias]
	if !ok || lib == nil {
		return nil, "", fmt.Errorf("library %q is not imported", alias)
	}
	if lib.LibraryPath != sel.LibraryPath {
		return nil, "", fmt.Errorf(
			"library %q resolves to %q, expected %q",
			alias, lib.LibraryPath, sel.LibraryPath,
		)
	}
	return lib, alias, nil
}

func (e *Executor) resourceRegistrationForBinding(
	rs *runState,
	addr string,
	sel *state.Binding,
) (ResourceRegistration, string, error) {
	alias, typeName, ok := bindingParts(sel)
	if !ok {
		return nil, "", fmt.Errorf("missing binding for %q", addr)
	}
	lib, _, err := e.libraryForBinding(rs, addr, sel)
	if err != nil {
		return nil, "", err
	}
	rt, ok := lib.Resources[typeName]
	if !ok {
		return nil, "", fmt.Errorf("library %s has no resource %q", alias, typeName)
	}
	return rt, alias, nil
}

func (e *Executor) verifyPriorResourceBindings(
	rs *runState, entries []*state.Entry, suffix string,
) error {
	for _, ent := range entries {
		if ent == nil || ent.Composite || ent.Category != string(NodeResource) {
			continue
		}
		if _, _, err := e.resourceRegistrationForBinding(
			rs, ent.Address, bindingFromEntry(ent),
		); err != nil {
			return diagnostic.Context(ent.Address+suffix, err)
		}
	}
	return nil
}

// evalBody evaluates an object literal body to a map[string]any of input
// values. `@`-prefixed meta keys are runtime metadata and skipped.
func evalBody(body lang.Expr, ec *EvalContext) (map[string]any, error) {
	value, err := evaluateBody(body, ec)
	if err != nil {
		return nil, err
	}
	return value.ordinaryMap()
}

// mergeAttrs returns the attribute view the reference layer sees for a
// node: its inputs with its outputs laid over them, so a computed or
// normalized output wins over a declared input of the same name. An
// input that has no same-named output stays readable at its declared
// value, which is why a downstream reference to a plain input resolves
// without the resource having to echo it into its output struct. Either
// map may be nil.
func mergeAttrs(inputs, outputs map[string]any) map[string]any {
	merged := make(map[string]any, len(inputs)+len(outputs))
	maps.Copy(merged, inputs)
	maps.Copy(merged, outputs)
	return merged
}

func getOrCreate(m map[string]any, key string) map[string]any {
	if v, ok := m[key]; ok {
		if mm, ok := v.(map[string]any); ok {
			return mm
		}
	}
	nm := make(map[string]any)
	m[key] = nm
	return nm
}

// mapify reduces a typed result struct to a map[string]any using its
// `ub` field tags (see ubFieldKey). Each field's value is canonicalized to
// the closed set of types unobin's runtime carries (string, int64,
// float64, bool, nil, []any, map[string]any), so named numeric types
// like time.Duration come back as int64 rather than leaking their
// Go-specific stringer through the renderer. Maps pass through; nil
// yields nil; anything else (non-struct, non-map) yields nil.
func mapify(v any) (map[string]any, error) {
	value, err := canonicalize(reflect.ValueOf(v))
	if err != nil {
		return nil, err
	}
	if value == nil {
		return nil, nil
	}
	m, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("output must be an object, got %T", v)
	}
	return m, nil
}

// ubFieldKey returns the map key for a struct field under the ub tag
// convention, plus whether the field is skipped (`ub:"-"`). The
// decoder matches keys by the same rule, so a value mapify writes out
// reads back into the same field.
func ubFieldKey(field reflect.StructField) (key string, skip bool) {
	tag := ub.ParseTag(field.Tag.Get("ub"))
	if tag.Skip {
		return "", true
	}
	return tag.FieldName(field.Name), false
}

// canonicalize collapses a reflect.Value to one of the runtime's
// canonical Go types so downstream code (eval, render, state I/O)
// sees the same value forms regardless of whether the value came
// fresh from a library struct or back out of the state encoder. A
// named numeric type such as time.Duration normalizes to its
// underlying int64 (nanoseconds, in Duration's case).
func canonicalize(v reflect.Value) (any, error) {
	if !v.IsValid() {
		return nil, nil
	}
	switch v.Kind() {
	case reflect.Bool:
		return v.Bool(), nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int(), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		if v.Uint() > math.MaxInt64 {
			return nil, fmt.Errorf("%s exceeds runtime integer range", v.Type())
		}
		return int64(v.Uint()), nil
	case reflect.Float32, reflect.Float64:
		return v.Float(), nil
	case reflect.String:
		return v.String(), nil
	case reflect.Interface, reflect.Pointer:
		if v.IsNil() {
			return nil, nil
		}
		return canonicalize(v.Elem())
	case reflect.Slice, reflect.Array:
		out := make([]any, v.Len())
		for i := range v.Len() {
			value, err := canonicalize(v.Index(i))
			if err != nil {
				return nil, fmt.Errorf("[%d]: %w", i, err)
			}
			out[i] = value
		}
		return out, nil
	case reflect.Map:
		if v.Type().Key().Kind() != reflect.String {
			return nil, fmt.Errorf("map key must be string")
		}
		out := make(map[string]any, v.Len())
		iter := v.MapRange()
		for iter.Next() {
			value, err := canonicalize(iter.Value())
			if err != nil {
				return nil, fmt.Errorf("%s: %w", iter.Key().String(), err)
			}
			out[iter.Key().String()] = value
		}
		return out, nil
	case reflect.Struct:
		if t, ok := v.Interface().(time.Time); ok {
			return t.Format(time.RFC3339Nano), nil
		}
		metadata, err := ub.ObjectMetadata(v.Type())
		if err != nil {
			return nil, err
		}
		out := make(map[string]any, len(metadata.Fields))
		for name, i := range metadata.Fields {
			value, err := canonicalize(v.Field(i))
			if err != nil {
				return nil, fmt.Errorf("%s.%s: %w", v.Type(), name, err)
			}
			out[name] = value
		}
		if metadata.Remain >= 0 {
			iter := v.Field(metadata.Remain).MapRange()
			for iter.Next() {
				name := iter.Key().String()
				if _, ok := metadata.Fields[name]; ok {
					return nil, fmt.Errorf("%s: remainder key %q conflicts with declared field", v.Type(), name)
				}
				value, err := canonicalize(iter.Value())
				if err != nil {
					return nil, fmt.Errorf("%s.%s: %w", v.Type(), name, err)
				}
				out[name] = value
			}
		}
		return out, nil
	}
	return nil, fmt.Errorf("cannot convert %s to runtime value", v.Type())
}
