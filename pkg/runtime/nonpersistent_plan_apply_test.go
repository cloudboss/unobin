package runtime

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/sdk/cfg"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

type npSessionConfig struct {
	Endpoint *string
	Name     string `ub:"name"`
	Token    string `ub:"token,allow-nonpersistent"`
}

type npLibraryConfig struct {
	Region  string          `ub:"region"`
	Token   string          `ub:"token,allow-nonpersistent"`
	Session npSessionConfig `ub:"session"`
}

type npLookupOutput struct {
	Secret  string         `ub:"secret"`
	Entries map[string]any `ub:"entries"`
}

type npLookup struct {
	Key   string `ub:"key"`
	state *npHarness
}

func (l *npLookup) Read(_ context.Context, _ any) (*npLookupOutput, error) {
	n := l.state.lookupCalls.Add(1)
	l.state.mu.Lock()
	l.state.lookupKeys = append(l.state.lookupKeys, l.Key)
	failErr := l.state.lookupFail
	stable := l.state.stableSecret
	l.state.mu.Unlock()
	if failErr != nil {
		return nil, failErr
	}
	secret := fmt.Sprintf("secret-%s-%d", l.Key, n)
	if stable {
		secret = "secret-" + l.Key + "-stable"
	}
	return &npLookupOutput{
		Secret:  secret,
		Entries: map[string]any{"a": "one"},
	}, nil
}

type npEchoOutput struct {
	Echo string `ub:"echo"`
}

type npEcho struct {
	Name  string `ub:"name"`
	state *npHarness
}

func (d *npEcho) Read(_ context.Context, c *npLibraryConfig) (*npEchoOutput, error) {
	d.state.mu.Lock()
	if c != nil {
		d.state.dataConfigs = append(d.state.dataConfigs, *c)
	}
	d.state.mu.Unlock()
	return &npEchoOutput{Echo: d.Name}, nil
}

type npItemOutput struct {
	ID string `ub:"id"`
}

type npItem struct {
	Name  string `ub:"name"`
	state *npHarness
}

func (r *npItem) Create(_ context.Context, c *npLibraryConfig) (*npItemOutput, error) {
	r.state.mu.Lock()
	if c != nil {
		r.state.resourceConfigs = append(r.state.resourceConfigs, *c)
	}
	r.state.mu.Unlock()
	return &npItemOutput{ID: "id-" + r.Name}, nil
}

func (r *npItem) Read(
	_ context.Context, c *npLibraryConfig, prior Prior[npItem, *npItemOutput, *npLibraryConfig],
) (*npItemOutput, error) {
	r.state.mu.Lock()
	if c != nil {
		r.state.resourceReadConfigs = append(r.state.resourceReadConfigs, *c)
	}
	r.state.events = append(r.state.events, "read "+prior.Inputs.Name)
	missing := r.state.missingItems[prior.Inputs.Name]
	r.state.mu.Unlock()
	if missing {
		return nil, ErrNotFound
	}
	return prior.Outputs, nil
}

func (r *npItem) Update(
	_ context.Context, c *npLibraryConfig, _ Prior[npItem, *npItemOutput, *npLibraryConfig],
) (*npItemOutput, error) {
	r.state.mu.Lock()
	if c != nil {
		r.state.resourceConfigs = append(r.state.resourceConfigs, *c)
	}
	r.state.mu.Unlock()
	return &npItemOutput{ID: "id-" + r.Name}, nil
}

func (r *npItem) Delete(
	_ context.Context, c *npLibraryConfig, prior Prior[npItem, *npItemOutput, *npLibraryConfig],
) error {
	r.state.mu.Lock()
	if c != nil {
		r.state.resourceDeleteConfigs = append(r.state.resourceDeleteConfigs, *c)
	}
	r.state.events = append(r.state.events, "delete "+prior.Inputs.Name)
	r.state.mu.Unlock()
	return nil
}

type npPingOutput struct {
	OK bool `ub:"ok"`
}

type npPing struct {
	Name  string `ub:"name"`
	state *npHarness
}

func (a *npPing) Run(_ context.Context, c *npLibraryConfig) (*npPingOutput, error) {
	a.state.mu.Lock()
	if c != nil {
		a.state.actionConfigs = append(a.state.actionConfigs, *c)
	}
	a.state.mu.Unlock()
	return &npPingOutput{OK: true}, nil
}

type npBaseOutput struct {
	Out string `ub:"out"`
}

type npBase struct {
	Name  string `ub:"name"`
	state *npHarness
}

func (b *npBase) Create(_ context.Context, _ any) (*npBaseOutput, error) {
	return &npBaseOutput{Out: b.Name}, nil
}

func (b *npBase) Read(
	_ context.Context, _ any, prior Prior[npBase, *npBaseOutput, any],
) (*npBaseOutput, error) {
	if b.state != nil {
		b.state.mu.Lock()
		b.state.events = append(b.state.events, "read "+prior.Inputs.Name)
		b.state.mu.Unlock()
	}
	return prior.Outputs, nil
}

func (b *npBase) Update(
	_ context.Context, _ any, _ Prior[npBase, *npBaseOutput, any],
) (*npBaseOutput, error) {
	return &npBaseOutput{Out: b.Name}, nil
}

func (b *npBase) Delete(_ context.Context, _ any, prior Prior[npBase, *npBaseOutput, any]) error {
	if b.state != nil {
		b.state.mu.Lock()
		b.state.events = append(b.state.events, "delete "+prior.Inputs.Name)
		b.state.mu.Unlock()
	}
	return nil
}

type npHarness struct {
	mu                    sync.Mutex
	lookupCalls           atomic.Int64
	flipCalls             atomic.Int64
	lookupFail            error
	stableSecret          bool
	missingItems          map[string]bool
	events                []string
	lookupKeys            []string
	resourceConfigs       []npLibraryConfig
	resourceReadConfigs   []npLibraryConfig
	resourceDeleteConfigs []npLibraryConfig
	actionConfigs         []npLibraryConfig
	dataConfigs           []npLibraryConfig
}

func newNPLibraries(h *npHarness, requiredAPI string) map[string]*Library {
	authLib := &Library{
		Name:        "auth",
		LibraryPath: "example.com/auth",
		DataSources: map[string]DataSourceRegistration{
			"lookup": MakeDataSourceWith[npLookup, *npLookupOutput, any](
				func() *npLookup { return &npLookup{state: h} },
			),
		},
	}
	exampleLib := &Library{
		Name:          "example",
		LibraryPath:   "example.com/example",
		Compatibility: LibraryCompatibility{RequiredAPI: requiredAPI},
		Configuration: &cfg.ConfigurationType[*npLibraryConfig]{
			New: func() *npLibraryConfig { return &npLibraryConfig{} },
		},
		Functions: map[string]FunctionType{
			"flip": {Func: func([]any) (any, error) {
				return h.flipCalls.Add(1) == 1, nil
			}},
		},
		DataSources: map[string]DataSourceRegistration{
			"echo": MakeDataSourceWith[npEcho, *npEchoOutput, *npLibraryConfig](
				func() *npEcho { return &npEcho{state: h} },
			),
		},
		Resources: map[string]ResourceRegistration{
			"item": MakeResourceWith[npItem, *npItemOutput, *npLibraryConfig](
				ResourceDefinition[npItem, *npItemOutput, *npLibraryConfig]{SchemaVersion: 1},
				func() *npItem { return &npItem{state: h} },
			),
		},
		Actions: map[string]ActionRegistration{
			"ping": MakeActionWith[npPing, *npPingOutput, *npLibraryConfig](
				func() *npPing { return &npPing{state: h} },
			),
		},
	}
	plainLib := &Library{
		Name:        "plain",
		LibraryPath: "example.com/plain",
		Resources: map[string]ResourceRegistration{
			"base": MakeResourceWith[npBase, *npBaseOutput, any](
				ResourceDefinition[npBase, *npBaseOutput, any]{SchemaVersion: 1},
				func() *npBase { return &npBase{state: h} },
			),
		},
	}
	return map[string]*Library{
		"auth":    authLib,
		"example": exampleLib,
		"plain":   plainLib,
	}
}

func buildNPExecutor(
	t *testing.T,
	fixture string,
	libs map[string]*Library,
	store state.Backend,
	inputs map[string]any,
	nonpersistentAddrs ...string,
) *Executor {
	t.Helper()
	src := ubtest.ReadValidFixture(t, "testdata/ub/nonpersistent", fixture)
	body := syntaxFactoryBody(t, src)
	dag := BuildSyntaxDAG(body, libs)
	for _, addr := range nonpersistentAddrs {
		node, ok := dag.Nodes[addr]
		require.True(t, ok, "missing node %s", addr)
		node.Nonpersistent = true
	}
	return &Executor{
		DAG:          dag,
		SyntaxSource: &body,
		Libraries:    libs,
		Inputs:       inputs,
		Store:        store,
		Factory:      state.FactoryInfo{Name: "np-test", Version: "v1", ContentRevision: "r1"},
		Parallelism:  1,
	}
}

func attachNPComposite(
	t *testing.T, libs map[string]*Library, export, fixture string,
) {
	t.Helper()
	src := ubtest.ReadValidFixture(t, "testdata/ub/nonpersistent", fixture)
	body := syntaxFactoryBody(t, src)
	bundle := libs["bundle"]
	if bundle == nil {
		bundle = &Library{
			Name:           "bundle",
			LibraryPath:    "example.com/bundle",
			DataComposites: map[string]*CompositeType{},
		}
		libs["bundle"] = bundle
	}
	bundle.DataComposites[export] = &CompositeType{
		SyntaxBody: &body,
		Libraries: map[string]*Library{
			"auth":    libs["auth"],
			"example": libs["example"],
			"plain":   libs["plain"],
		},
	}
}

func TestReplacementUsesSavedConfigurationDefaults(t *testing.T) {
	h := &npHarness{}
	libs := newNPLibraries(h, "1.2")
	lib := libs["example"]
	lib.Schema = &LibrarySchema{
		HasConfiguration: true,
		ConfigurationDefaults: []lang.DefaultSpec{
			{Field: "input.session.endpoint", Value: "'cluster-a'"},
		},
	}
	def := testResourceDefinition[npItem, *npItemOutput, *npLibraryConfig]()
	def.Replace.ConfigurationFields = []AnyConfigurationField[*npLibraryConfig]{
		ConfigurationField(func(c *npLibraryConfig) **string { return &c.Session.Endpoint }),
	}
	lib.Resources["item"] = MakeResourceWith(def, func() *npItem { return &npItem{state: h} })
	store := newStateStore(t)
	executor := func(clear bool) *Executor {
		return buildNPExecutor(t, "defaulted-configuration", libs, store,
			map[string]any{"clear": clear}, "data-source.session")
	}
	ctx := context.Background()
	want := map[string]any{"session": map[string]any{"endpoint": "cluster-a"}}
	initial := executor(false)
	plan, err := initial.Plan(ctx)
	require.NoError(t, err)
	config := findStep(t, plan, "resource.item").Configuration
	public, err := config.PublicMap()
	require.NoError(t, err)
	require.Equal(t, want, public)
	require.Equal(t, state.ProjectionTemporary, config.Members["token"].Kind)
	encoded, err := EncodePlan(plan)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "secret-")
	_, err = planAndApplyExisting(initial, plan)
	require.NoError(t, err)
	require.Equal(t, new("cluster-a"), h.resourceConfigs[0].Session.Endpoint)
	require.Contains(t, h.resourceConfigs[0].Token, "secret-")
	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	require.Equal(t, config, snap.Find("resource.item").Configuration)

	plan, err = executor(false).Plan(ctx)
	require.NoError(t, err)
	require.Equal(t, DecisionNoOp, findStep(t, plan, "resource.item").Decision)
	next := executor(true)
	plan, err = next.Plan(ctx)
	require.NoError(t, err)
	step := findStep(t, plan, "resource.item")
	require.Equal(t, DecisionReplace, step.Decision)
	require.Equal(t, []string{"session.endpoint"}, step.ReplacementReasons)
	_, err = planAndApplyExisting(next, plan)
	require.NoError(t, err)
	require.Nil(t, h.resourceConfigs[1].Session.Endpoint)
}

func TestNonpersistentConsumersExcludeSecretsAndCheckPublicConfigDrift(t *testing.T) {
	h := &npHarness{}
	libs := newNPLibraries(h, "1.2")
	store := newStateStore(t)

	planExec := buildNPExecutor(
		t, "consumers", libs, store, map[string]any{"region": "east"}, "data-source.session",
	)
	plan, err := planExec.Plan(context.Background())
	require.NoError(t, err)
	require.Equal(t, int64(1), h.lookupCalls.Load())

	planBytes, err := EncodePlan(plan)
	require.NoError(t, err)
	require.NotContains(t, string(planBytes), "secret-")
	require.Contains(t, string(planBytes), `"east"`)
	require.Contains(t, string(planBytes), `"temporary"`)

	pf, err := DecodePlan(planBytes)
	require.NoError(t, err)

	// Public config drift before applying saved plan must fail before running callbacks.
	driftExec := buildNPExecutor(
		t, "consumers", libs, store, map[string]any{"region": "west"}, "data-source.session",
	)
	driftedPlan := *pf
	driftedPlan.Inputs = map[string]any{"region": "west"}
	_, err = driftExec.ApplyPlan(context.Background(), &driftedPlan)
	require.ErrorContains(t, err, "configuration changed since the plan was computed")
	require.Empty(t, h.resourceConfigs)
	require.Empty(t, h.actionConfigs)

	// Fresh executor applying original plan runs lookup fresh (token rotates) and succeeds.
	applyExec := buildNPExecutor(
		t, "consumers", libs, store, map[string]any{"region": "east"}, "data-source.session",
	)
	_, err = applyExec.ApplyPlan(context.Background(), pf)
	require.NoError(t, err)
	require.GreaterOrEqual(t, h.lookupCalls.Load(), int64(3))
	require.Len(t, h.resourceConfigs, 1)
	require.Equal(t, "east", h.resourceConfigs[0].Region)
	require.Contains(t, h.resourceConfigs[0].Token, "secret-k-")
	require.Len(t, h.actionConfigs, 1)
	require.Equal(t, h.resourceConfigs[0].Token, h.actionConfigs[0].Token)

	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	require.Nil(t, snap.Find("data-source.session"))
	require.NotNil(t, snap.Find("data-source.persisted"))
	require.NotNil(t, snap.Find("resource.item"))
	require.NotNil(t, snap.Find("action.ping"))

	snapBytes, err := state.EncodeSnapshot(snap)
	require.NoError(t, err)
	require.NotContains(t, string(snapBytes), "secret-")
	require.Contains(t, string(snapBytes), `"east"`)
	require.Contains(t, string(snapBytes), `"temporary"`)
}

func TestNonpersistentDisallowedDestinationsAreRejected(t *testing.T) {
	cases := []struct {
		name      string
		fixture   string
		api       string
		composite bool
		wantErr   string
	}{
		{
			name:    "resource input",
			fixture: "bad-resource-input",
			api:     "1.2",
			wantErr: "nonpersistent data source values cannot be used here",
		},
		{
			name:    "action input",
			fixture: "bad-action-input",
			api:     "1.2",
			wantErr: "nonpersistent data source values cannot be used here",
		},
		{
			name:    "action trigger",
			fixture: "bad-action-trigger",
			api:     "1.2",
			wantErr: "nonpersistent data source values cannot be used here",
		},
		{
			name:    "persisted data source input",
			fixture: "bad-persisted-data-input",
			api:     "1.2",
			wantErr: "nonpersistent data source values cannot be used here",
		},
		{
			name:    "root output",
			fixture: "bad-root-output",
			api:     "1.2",
			wantErr: "nonpersistent data source values cannot be used here",
		},
		{
			name:    "for-each iterable",
			fixture: "bad-foreach",
			api:     "1.2",
			wantErr: "nonpersistent data source values cannot be used here",
		},
		{
			name:    "untagged configuration field",
			fixture: "bad-untagged-config",
			api:     "1.2",
			wantErr: "require allow-nonpersistent",
		},
		{
			name:      "persisted composite output",
			fixture:   "bad-persisted-composite-output",
			api:       "1.2",
			composite: true,
			wantErr:   "nonpersistent data source values cannot be used here",
		},
		{
			name:    "library api below 1.2 rejects nonpersistent config",
			fixture: "consumers",
			api:     "1.1",
			wantErr: "1.2",
		},
		{
			name:    "pending nonpersistent value rejected in resource input",
			fixture: "bad-pending-resource-input",
			api:     "1.2",
			wantErr: "nonpersistent data source values cannot be used here",
		},
		{
			name:    "whole temporary container rejected when only child is tagged",
			fixture: "bad-whole-container-config",
			api:     "1.2",
			wantErr: "require allow-nonpersistent",
		},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			h := &npHarness{}
			libs := newNPLibraries(h, tt.api)
			if tt.composite {
				attachNPComposite(t, libs, "persisted", "bad-persisted-composite-body")
			}
			exec := buildNPExecutor(
				t, tt.fixture, libs, newStateStore(t),
				map[string]any{"region": "east"}, "data-source.session",
			)
			_, err := exec.Plan(context.Background())
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestPersistenceConditionalMergeOverrideChecksPublicConfiguration(t *testing.T) {
	h := &npHarness{}
	libs := newNPLibraries(h, "1.2")
	store := newStateStore(t)

	planExec := buildNPExecutor(
		t, "merge-conditional-override", libs, store,
		map[string]any{"choose": true, "region": "east"}, "data-source.token",
	)
	plan, err := planExec.Plan(context.Background())
	require.NoError(t, err)
	planBytes, err := EncodePlan(plan)
	require.NoError(t, err)
	require.NotContains(t, string(planBytes), "secret-")
	require.Contains(t, string(planBytes), `"east"`)

	pf, err := DecodePlan(planBytes)
	require.NoError(t, err)
	pf.Inputs = map[string]any{"choose": true, "region": "west"}

	applyExec := buildNPExecutor(
		t, "merge-conditional-override", libs, store,
		map[string]any{"choose": true, "region": "west"}, "data-source.token",
	)
	_, err = applyExec.ApplyPlan(context.Background(), pf)
	require.ErrorContains(t, err, "configuration changed since the plan was computed")
	require.Empty(t, h.resourceConfigs)
}

func TestPersistenceSelectedComprehensionPreservesPublicConfiguration(t *testing.T) {
	h := &npHarness{}
	libs := newNPLibraries(h, "1.2")
	store := newStateStore(t)

	planExec := buildNPExecutor(
		t, "comprehension-selected-session", libs, store,
		map[string]any{"region": "east"}, "data-source.token",
	)
	plan, err := planExec.Plan(context.Background())
	require.NoError(t, err)
	planBytes, err := EncodePlan(plan)
	require.NoError(t, err)
	require.NotContains(t, string(planBytes), "secret-")
	require.Contains(t, string(planBytes), `"east"`)

	pf, err := DecodePlan(planBytes)
	require.NoError(t, err)
	pf.Inputs = map[string]any{"region": "west"}

	applyExec := buildNPExecutor(
		t, "comprehension-selected-session", libs, store,
		map[string]any{"region": "west"}, "data-source.token",
	)
	_, err = applyExec.ApplyPlan(context.Background(), pf)
	require.ErrorContains(t, err, "configuration changed since the plan was computed")
	require.Empty(t, h.resourceConfigs)
}

func TestPersistenceComprehensionPreservesEvaluatedBranch(t *testing.T) {
	h := &npHarness{}
	libs := newNPLibraries(h, "1.2")
	store := newStateStore(t)

	planExec := buildNPExecutor(
		t, "comprehension-changing-condition", libs, store,
		map[string]any{"region": "east"}, "data-source.token",
	)
	plan, err := planExec.Plan(context.Background())
	require.NoError(t, err)
	require.Equal(t, int64(1), h.flipCalls.Load())

	planBytes, err := EncodePlan(plan)
	require.NoError(t, err)
	require.NotContains(t, string(planBytes), "secret-")
	require.Contains(t, string(planBytes), `"east"`)
}

func TestUnsavedRepeatedCompositeConditionalInputsStayOutOfState(t *testing.T) {
	h := &npHarness{}
	libs := newNPLibraries(h, "1.2")
	attachNPComposite(t, libs, "app", "repeated-conditional-input-body")
	store := newStateStore(t)

	inputs := map[string]any{"items": map[string]any{"a": true, "b": false}}
	planExec := buildNPExecutor(
		t, "repeated-conditional-input", libs, store, inputs,
		"data-source.token", "data-source.app",
	)
	plan, err := planExec.Plan(context.Background())
	require.NoError(t, err)
	planBytes, err := EncodePlan(plan)
	require.NoError(t, err)
	require.NotContains(t, string(planBytes), "secret-")

	pf, err := DecodePlan(planBytes)
	require.NoError(t, err)
	applyExec := buildNPExecutor(
		t, "repeated-conditional-input", libs, store, inputs,
		"data-source.token", "data-source.app",
	)
	_, err = applyExec.ApplyPlan(context.Background(), pf)
	require.NoError(t, err)

	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	snapBytes, err := state.EncodeSnapshot(snap)
	require.NoError(t, err)
	require.NotContains(t, string(snapBytes), "secret-")

	scopeA := snap.FindScope("data-source.app['a']")
	require.NotNil(t, scopeA)
	argsA, err := scopeA.Arguments.PublicMap()
	require.NoError(t, err)
	require.Equal(t, map[string]any{"session": map[string]any{"name": "a"}}, argsA)

	scopeB := snap.FindScope("data-source.app['b']")
	require.NotNil(t, scopeB)
	argsB, err := scopeB.Arguments.PublicMap()
	require.NoError(t, err)
	require.Equal(t, map[string]any{"session": map[string]any{"name": "b", "token": "public"}}, argsB)
}

func TestPersistenceCompositeComprehensionUsesCallerScope(t *testing.T) {
	h := &npHarness{}
	libs := newNPLibraries(h, "1.2")
	attachNPComposite(t, libs, "app", "composite-comprehension-scope-body")
	store := newStateStore(t)

	inputs := map[string]any{"choose": true, "region": "east"}
	planExec := buildNPExecutor(
		t, "composite-comprehension-scope", libs, store, inputs,
		"data-source.token", "data-source.app",
	)
	plan, err := planExec.Plan(context.Background())
	require.NoError(t, err)
	planBytes, err := EncodePlan(plan)
	require.NoError(t, err)
	require.NotContains(t, string(planBytes), "secret-")
	require.Contains(t, string(planBytes), `"east"`)

	pf, err := DecodePlan(planBytes)
	require.NoError(t, err)
	applyExec := buildNPExecutor(
		t, "composite-comprehension-scope", libs, store, inputs,
		"data-source.token", "data-source.app",
	)
	_, err = applyExec.ApplyPlan(context.Background(), pf)
	require.NoError(t, err)

	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	snapBytes, err := state.EncodeSnapshot(snap)
	require.NoError(t, err)
	require.NotContains(t, string(snapBytes), "secret-")
	require.Contains(t, string(snapBytes), `"east"`)
}

func TestUnsavedCompositeLookupWaitsForUpstreamUpdate(t *testing.T) {
	h := &npHarness{}
	libs := newNPLibraries(h, "1.2")
	attachNPComposite(t, libs, "app", "composite-upstream-body")
	store := newStateStore(t)

	first := buildNPExecutor(
		t, "composite-upstream-update", libs, store,
		map[string]any{"label": "initial"}, "data-source.token", "data-source.app",
	)
	firstPlan, err := first.Plan(context.Background())
	require.NoError(t, err)
	firstBytes, err := EncodePlan(firstPlan)
	require.NoError(t, err)
	firstPF, err := DecodePlan(firstBytes)
	require.NoError(t, err)
	_, err = first.ApplyPlan(context.Background(), firstPF)
	require.NoError(t, err)

	h.mu.Lock()
	h.lookupKeys = nil
	h.resourceConfigs = nil
	h.resourceReadConfigs = nil
	h.mu.Unlock()

	secondPlanExec := buildNPExecutor(
		t, "composite-upstream-update", libs, store,
		map[string]any{"label": "changed"}, "data-source.token", "data-source.app",
	)
	secondPlan, err := secondPlanExec.Plan(context.Background())
	require.NoError(t, err)
	secondBytes, err := EncodePlan(secondPlan)
	require.NoError(t, err)
	secondPF, err := DecodePlan(secondBytes)
	require.NoError(t, err)

	secondApplyExec := buildNPExecutor(
		t, "composite-upstream-update", libs, store,
		map[string]any{"label": "changed"}, "data-source.token", "data-source.app",
	)
	_, err = secondApplyExec.ApplyPlan(context.Background(), secondPF)
	require.NoError(t, err)

	require.Contains(t, h.lookupKeys, "changed")
	require.NotEmpty(t, h.resourceReadConfigs)
	lastCfg := h.resourceReadConfigs[len(h.resourceReadConfigs)-1]
	require.Contains(t, lastCfg.Token, "secret-changed-")
}

func TestCompositeMergedPublicArgumentWaitsForUnsavedInput(t *testing.T) {
	h := &npHarness{}
	libs := newNPLibraries(h, "1.2")
	attachNPComposite(t, libs, "app", "composite-public-merge-body")
	store := newStateStore(t)

	planExec := buildNPExecutor(
		t, "composite-public-merge-argument", libs, store, nil,
		"data-source.token", "data-source.app",
	)
	plan, err := planExec.Plan(context.Background())
	require.NoError(t, err)
	planBytes, err := EncodePlan(plan)
	require.NoError(t, err)
	pf, err := DecodePlan(planBytes)
	require.NoError(t, err)

	applyExec := buildNPExecutor(
		t, "composite-public-merge-argument", libs, store, nil,
		"data-source.token", "data-source.app",
	)
	_, err = applyExec.ApplyPlan(context.Background(), pf)
	require.NoError(t, err)
	require.Len(t, h.resourceConfigs, 1)
	require.Equal(t, "east", h.resourceConfigs[0].Region)
}

func TestSyntaxPersistMetaKeyControlsNonpersistence(t *testing.T) {
	h := &npHarness{}
	libs := newNPLibraries(h, "1.2")
	store := newStateStore(t)

	// No manual Nonpersistent overrides; @persist: false comes directly from UB source.
	exec := buildNPExecutor(t, "syntax-persist", libs, store, map[string]any{"region": "east"})
	require.True(t, exec.DAG.Nodes["data-source.session"].Nonpersistent)
	require.False(t, exec.DAG.Nodes["data-source.persisted"].Nonpersistent)

	plan, err := exec.Plan(context.Background())
	require.NoError(t, err)
	raw, err := EncodePlan(plan)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "secret-")
	pf, err := DecodePlan(raw)
	require.NoError(t, err)

	applyExec := buildNPExecutor(t, "syntax-persist", libs, store, map[string]any{"region": "east"})
	_, err = applyExec.ApplyPlan(context.Background(), pf)
	require.NoError(t, err)

	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	require.Nil(t, snap.Find("data-source.session"))
	require.NotNil(t, snap.Find("data-source.persisted"))
	require.NotNil(t, snap.Find("resource.item"))
	snapBytes, err := state.EncodeSnapshot(snap)
	require.NoError(t, err)
	require.NotContains(t, string(snapBytes), "secret-")
}

func TestRepeatedNonpersistentDataSourceEmptyAndDeferred(t *testing.T) {
	newLibs := func() map[string]*Library {
		libs := pendingForEachLibraries()
		libs["auth"] = &Library{
			Name: "auth",
			DataSources: map[string]DataSourceRegistration{
				"lookup": MakeDataSource[pendingSecretLookupIn, *pendingSecretLookupOut, any](),
			},
		}
		return libs
	}
	info := state.FactoryInfo{Name: "np-repeated", Version: "v0", ContentRevision: "c0"}

	rejected := []struct {
		name string
		src  string
	}{
		{
			name: "empty repeated nonpersistent data source in for-each",
			src: `
data-sources: {
  session: auth.lookup {
    @persist:  false
    @for-each: {}
    key:       @each.key
  }
}
resources: {
  lg: core.log-group {
    @for-each: data-source.session
    name:      @each.key
  }
}
`,
		},
		{
			name: "empty repeated nonpersistent data source in root output",
			src: `
data-sources: {
  session: auth.lookup {
    @persist:  false
    @for-each: {}
    key:       @each.key
  }
}
outputs: {
  leaked: { value: data-source.session }
}
`,
		},
		{
			name: "deferred repeated nonpersistent data source in resource input",
			src: `
resources: {
  cluster: core.cluster { base: 'prod' }
  lg: core.log-group {
    name: data-source.session['a'].secret
  }
}
data-sources: {
  session: auth.lookup {
    @persist:  false
    @for-each: { a: resource.cluster.id }
    key:       @each.value
  }
}
`,
		},
		{
			name: "deferred repeated nonpersistent data source in for-each",
			src: `
resources: {
  cluster: core.cluster { base: 'prod' }
  lg: core.log-group {
    @for-each: data-source.session
    name:      @each.key
  }
}
data-sources: {
  session: auth.lookup {
    @persist:  false
    @for-each: { a: resource.cluster.id }
    key:       @each.value
  }
}
`,
		},
	}

	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			exec := planTestExecutor(t, tc.src, newLibs(), newStateStore(t), info)
			_, err := exec.Plan(t.Context())
			require.Error(t, err)
			require.ErrorContains(t, err, "nonpersistent data source values cannot be used here")
		})
	}

	t.Run("deferred repeated source flows to nonpersistent consumer", func(t *testing.T) {
		src := `
resources: {
  cluster: core.cluster { base: 'prod' }
}
data-sources: {
  session: auth.lookup {
    @persist:  false
    @for-each: { a: resource.cluster.id }
    key:       @each.value
  }
  downstream: auth.lookup {
    @persist: false
    key:      data-source.session['a'].secret
  }
}
`
		exec := planTestExecutor(t, src, newLibs(), newStateStore(t), info)
		plan, err := exec.Plan(t.Context())
		require.NoError(t, err)
		step := findStep(t, plan, "data-source.downstream")
		require.NotNil(t, step)
		require.Equal(t, []string{"data-source.session['a'].secret"}, step.UnresolvedInputs["key"])

		_, err = planAndApplyExisting(exec, plan)
		require.NoError(t, err)
	})
}
