package runtime

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/encoding/ub"
	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/sdk/state"
	"github.com/cloudboss/unobin/pkg/state/local"
)

func TestDefaultLiteralReuse(t *testing.T) {
	ubtest.Run(t, "testdata/ub/default-literals", func(name string, src []byte) (string, []string) {
		file, err := lang.ParseSource(name+".ub", src)
		require.NoError(t, err)
		literal, err := lang.FormatExpr(file.Body.Fields[0].Value)
		require.NoError(t, err)
		specs := []lang.DefaultSpec{{Field: "input.options", Value: literal}}
		var got strings.Builder
		var first lang.Expr
		for _, prefix := range []string{"", "next "} {
			var cache defaultLiterals
			for _, key := range []string{"a", "b"} {
				inputs := map[string]any{}
				require.NoError(t, cache.overlayDefaults(inputs, specs, nil))
				expr := cache.expressions[literal]
				require.NotNil(t, expr)
				if key == "a" {
					if first != nil {
						require.NotSame(t, first, expr)
					}
					first = expr
				} else {
					require.Same(t, first, expr)
				}
				value := inputs["options"].(map[string]any)
				if prefix == "" && key == "a" {
					value["child"].(map[string]any)["enabled"] = false
					value["labels"].([]any)[0] = "changed"
				}
				fmt.Fprintln(&got, prefix+key, value)
			}
		}
		return got.String(), nil
	})
}

func TestOverlayDefaults(t *testing.T) {
	value := func(field, value string) lang.DefaultSpec {
		return lang.DefaultSpec{Field: field, Value: value}
	}
	tests := []struct {
		name       string
		inputs     map[string]any
		specs      []lang.DefaultSpec
		unresolved map[string][]string
		want       map[string]any
		wantErr    string
	}{
		{
			name:   "fills a missing field",
			inputs: map[string]any{"name": "a"},
			specs:  []lang.DefaultSpec{value("input.mode", "420")},
			want:   map[string]any{"name": "a", "mode": int64(420)},
		},
		{
			name:   "keeps a null field",
			inputs: map[string]any{"mode": nil},
			specs:  []lang.DefaultSpec{value("input.mode", "420")},
			want:   map[string]any{"mode": nil},
		},
		{
			name:   "keeps a set value",
			inputs: map[string]any{"mode": int64(384)},
			specs:  []lang.DefaultSpec{value("input.mode", "420")},
			want:   map[string]any{"mode": int64(384)},
		},
		{
			name:   "keeps a set zero value",
			inputs: map[string]any{"mode": int64(0)},
			specs:  []lang.DefaultSpec{value("input.mode", "420")},
			want:   map[string]any{"mode": int64(0)},
		},
		{
			name:   "keeps a set false",
			inputs: map[string]any{"on": false},
			specs:  []lang.DefaultSpec{value("input.on", "true")},
			want:   map[string]any{"on": false},
		},
		{
			name:   "fills string and boolean literals",
			inputs: map[string]any{},
			specs: []lang.DefaultSpec{
				value("input.method", "'GET'"),
				value("input.follow", "true"),
				value("input.ratio", "0.5"),
			},
			want: map[string]any{"method": "GET", "follow": true, "ratio": 0.5},
		},
		{
			name:   "fills map and list literals",
			inputs: map[string]any{},
			specs: []lang.DefaultSpec{
				value("input.tags", "{ env: 'dev' }"),
				value("input.items", "['one', 'two']"),
			},
			want: map[string]any{
				"tags":  map[string]any{"env": "dev"},
				"items": []any{"one", "two"},
			},
		},
		{
			name: "keeps set map and list values",
			inputs: map[string]any{
				"tags":  map[string]any{"env": "prod"},
				"items": []any{"explicit"},
			},
			specs: []lang.DefaultSpec{
				value("input.tags", "{ env: 'dev' }"),
				value("input.items", "['one', 'two']"),
			},
			want: map[string]any{
				"tags":  map[string]any{"env": "prod"},
				"items": []any{"explicit"},
			},
		},
		{
			name:   "optional marker fills nothing",
			inputs: map[string]any{},
			specs:  []lang.DefaultSpec{{Field: "input.dir", Optional: true}},
			want:   map[string]any{},
		},
		{
			name:   "fills a nested field when its parent is present",
			inputs: map[string]any{"code": map[string]any{"inline": "x"}},
			specs:  []lang.DefaultSpec{value("input.code.retries", "3")},
			want: map[string]any{
				"code": map[string]any{"inline": "x", "retries": int64(3)},
			},
		},
		{
			name: "fills a nested field beside a pending field",
			inputs: map[string]any{"code": map[string]any{
				"inline": PendingValue{Refs: []string{"action.seed.value"}},
			}},
			specs:      []lang.DefaultSpec{value("input.code.retries", "3")},
			unresolved: map[string][]string{"code": {"action.seed.value"}},
			want: map[string]any{"code": map[string]any{
				"inline":  PendingValue{Refs: []string{"action.seed.value"}},
				"retries": int64(3),
			}},
		},
		{
			name:   "does not invent an absent parent object",
			inputs: map[string]any{},
			specs:  []lang.DefaultSpec{value("input.code.retries", "3")},
			want:   map[string]any{},
		},
		{
			name:   "does not descend into a null parent",
			inputs: map[string]any{"code": nil},
			specs:  []lang.DefaultSpec{value("input.code.retries", "3")},
			want:   map[string]any{"code": nil},
		},
		{
			name:   "does not descend into a non-object parent",
			inputs: map[string]any{"code": "inline"},
			specs:  []lang.DefaultSpec{value("input.code.retries", "3")},
			want:   map[string]any{"code": "inline"},
		},
		{
			name:       "skips a field waiting on an upstream output",
			inputs:     map[string]any{"mode": nil},
			specs:      []lang.DefaultSpec{value("input.mode", "420")},
			unresolved: map[string][]string{"mode": {"resource.core.thing.a.id"}},
			want:       map[string]any{"mode": nil},
		},
		{
			name:    "a literal that does not parse names the field",
			inputs:  map[string]any{},
			specs:   []lang.DefaultSpec{value("input.mode", "{")},
			wantErr: `default for "mode"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var cache defaultLiterals
			err := cache.overlayDefaults(tt.inputs, tt.specs, tt.unresolved)
			if tt.wantErr != "" {
				require.Error(t, err)
				require.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, tt.inputs)
		})
	}
}

// defaultsExecutor plans one fixture whose thing type declares a Value
// default for size and an Optional marker for region.
func defaultsExecutor(t *testing.T, fixture string) (*Executor, *local.Store) {
	t.Helper()
	libs := resourceModules(&resourceCounters{})
	libs["core"].Defaults = map[string][]lang.DefaultSpec{
		"resource.thing": {
			{Field: "input.size", Value: "7"},
			{Field: "input.region", Optional: true},
		},
	}
	src := ubtest.ReadValidFixture(t, "testdata/ub/defaults", fixture)
	store := newStateStore(t)
	dag, syntaxSource := syntaxDAGAndBody(t, src, libs)
	return &Executor{
		DAG:          dag,
		SyntaxSource: syntaxSource,
		Libraries:    libs,
		Store:        store,
		Factory:      state.FactoryInfo{Name: "t", Version: "v0", ContentRevision: "c0"},
	}, store
}

func TestPlanFillsDeclaredDefaults(t *testing.T) {
	exec, _ := defaultsExecutor(t, "default-size-omitted")
	plan, err := exec.Plan(context.Background())
	require.NoError(t, err)
	require.Len(t, plan.Steps, 1)
	require.Equal(t, map[string]any{"name": "a", "size": int64(7)}, plan.Steps[0].Inputs)
}

func TestPlanKeepsExplicitValueOverDefault(t *testing.T) {
	exec, _ := defaultsExecutor(t, "default-size-explicit")
	plan, err := exec.Plan(context.Background())
	require.NoError(t, err)
	require.Len(t, plan.Steps, 1)
	require.Equal(t, map[string]any{"name": "a", "size": int64(9)}, plan.Steps[0].Inputs)
}

type profileCapture struct {
	profiles []*string
}

func (c *profileCapture) add(profile *string) {
	if profile == nil {
		c.profiles = append(c.profiles, nil)
		return
	}
	value := *profile
	c.profiles = append(c.profiles, &value)
}

type profileResource struct {
	Name    string
	Profile *string

	capture *profileCapture
}

type profileResourceOutput struct {
	ID      string
	Name    string
	Profile *string
}

func (r *profileResource) Create(_ context.Context, _ any) (*profileResourceOutput, error) {
	r.capture.add(r.Profile)
	return profileOutput(r), nil
}

func (r *profileResource) Read(
	_ context.Context, _ any, prior Prior[profileResource, *profileResourceOutput, any],
) (*profileResourceOutput, error) {
	return prior.Outputs, nil
}

func (r *profileResource) Update(
	_ context.Context,
	_ any,
	_ Prior[profileResource, *profileResourceOutput, any],
) (*profileResourceOutput, error) {
	r.capture.add(r.Profile)
	return profileOutput(r), nil
}

func (r *profileResource) Delete(
	_ context.Context, _ any, _ Prior[profileResource, *profileResourceOutput, any],
) error {
	return nil
}

func profileResourceDefinition() ResourceDefinition[profileResource, *profileResourceOutput, any] {
	return ResourceDefinition[profileResource, *profileResourceOutput, any]{
		SchemaVersion: 1,
		Replace: Replacement[profileResource, *profileResourceOutput, any]{
			Fields: []AnyInputField[profileResource]{
				InputField(func(input *profileResource) *string { return &input.Name }),
			},
		},
	}
}

func profileOutput(r *profileResource) *profileResourceOutput {
	return &profileResourceOutput{
		ID:      "fake-" + r.Name,
		Name:    r.Name,
		Profile: r.Profile,
	}
}

func nullableDefaultExecutor(
	t *testing.T,
	fixture string,
	capture *profileCapture,
) *Executor {
	t.Helper()
	libs := map[string]*Library{
		"core": {
			Name: "core",
			Resources: map[string]ResourceRegistration{
				"profile": MakeResourceWith[profileResource, *profileResourceOutput, any](
					profileResourceDefinition(),
					func() *profileResource { return &profileResource{capture: capture} },
				),
			},
			Defaults: map[string][]lang.DefaultSpec{
				"resource.profile": {{Field: "input.profile", Value: "'dev'"}},
			},
		},
	}
	src := ubtest.ReadValidFixture(t, "testdata/ub/defaults", fixture)
	store := newStateStore(t)
	dag, syntaxSource := syntaxDAGAndBody(t, src, libs)
	return &Executor{
		DAG:          dag,
		SyntaxSource: syntaxSource,
		Libraries:    libs,
		Store:        store,
		Factory:      state.FactoryInfo{Name: "t", Version: "v0", ContentRevision: "c0"},
	}
}

func TestPlanFillsNullableDefaultWhenOmitted(t *testing.T) {
	exec := nullableDefaultExecutor(t, "nullable-default-omitted", &profileCapture{})
	plan, err := exec.Plan(context.Background())
	require.NoError(t, err)
	require.Len(t, plan.Steps, 1)
	require.Equal(t, map[string]any{"name": "a", "profile": "dev"}, plan.Steps[0].Inputs)
}

func TestPlanKeepsNullNullableDefault(t *testing.T) {
	exec := nullableDefaultExecutor(t, "nullable-default-null", &profileCapture{})
	plan, err := exec.Plan(context.Background())
	require.NoError(t, err)
	require.Len(t, plan.Steps, 1)
	require.Equal(t, map[string]any{"name": "a", "profile": nil}, plan.Steps[0].Inputs)
}

func TestPlanKeepsExplicitNullableDefaultValue(t *testing.T) {
	exec := nullableDefaultExecutor(t, "nullable-default-explicit", &profileCapture{})
	plan, err := exec.Plan(context.Background())
	require.NoError(t, err)
	require.Len(t, plan.Steps, 1)
	require.Equal(t, map[string]any{"name": "a", "profile": "prod"}, plan.Steps[0].Inputs)
}

func TestApplyDecodesOmittedNullableDefault(t *testing.T) {
	capture := &profileCapture{}
	exec := nullableDefaultExecutor(t, "nullable-default-omitted", capture)
	_, err := planAndApply(exec)
	require.NoError(t, err)
	require.Len(t, capture.profiles, 1)
	require.NotNil(t, capture.profiles[0])
	require.Equal(t, "dev", *capture.profiles[0])
}

func TestApplyDecodesNullNullableDefault(t *testing.T) {
	capture := &profileCapture{}
	exec := nullableDefaultExecutor(t, "nullable-default-null", capture)
	_, err := planAndApply(exec)
	require.NoError(t, err)
	require.Equal(t, []*string{nil}, capture.profiles)
}

func TestPlanRejectsNullForDefaultedNonPointer(t *testing.T) {
	libs := resourceModules(&resourceCounters{})
	libs["core"].Defaults = map[string][]lang.DefaultSpec{
		"resource.thing": {{Field: "input.size", Value: "7"}},
	}
	src := ubtest.ReadInvalidFixture(t, "testdata/ub/defaults", "default-size-null")
	dag, syntaxSource := syntaxDAGAndBody(t, src, libs)
	exec := &Executor{
		DAG:          dag,
		SyntaxSource: syntaxSource,
		Libraries:    libs,
		Store:        newStateStore(t),
		Factory:      state.FactoryInfo{Name: "t", Version: "v0", ContentRevision: "c0"},
	}
	_, err := exec.Plan(context.Background())
	require.Error(t, err)
	require.Contains(t, err.Error(), `field "size": required but is null`)
}

func referenceDefaultsExecutor(t *testing.T, fixture string) *Executor {
	t.Helper()
	libs := resourceModules(&resourceCounters{})
	libs["core"].Defaults = map[string][]lang.DefaultSpec{
		"resource.thing": {
			{Field: "input.tags", Value: "{}"},
			{Field: "input.items", Value: "[]"},
		},
	}
	src := ubtest.ReadValidFixture(t, "testdata/ub/defaults", fixture)
	store := newStateStore(t)
	dag, syntaxSource := syntaxDAGAndBody(t, src, libs)
	return &Executor{
		DAG:          dag,
		SyntaxSource: syntaxSource,
		Libraries:    libs,
		Store:        store,
		Factory:      state.FactoryInfo{Name: "t", Version: "v0", ContentRevision: "c0"},
	}
}

func TestPlanFillsDefaultedReferenceInputs(t *testing.T) {
	exec := referenceDefaultsExecutor(t, "default-reference-omitted")
	plan, err := exec.Plan(context.Background())
	require.NoError(t, err)
	require.Len(t, plan.Steps, 1)
	require.Equal(t, map[string]any{
		"name":  "a",
		"tags":  map[string]any{},
		"items": []any{},
	}, plan.Steps[0].Inputs)
}

func TestPlanKeepsExplicitReferenceInputsOverDefaults(t *testing.T) {
	exec := referenceDefaultsExecutor(t, "default-reference-explicit")
	plan, err := exec.Plan(context.Background())
	require.NoError(t, err)
	require.Len(t, plan.Steps, 1)
	require.Equal(t, map[string]any{
		"name":  "a",
		"tags":  map[string]any{"env": "prod"},
		"items": []any{"one"},
	}, plan.Steps[0].Inputs)
}

// TestPlanConstraintSeesDefault proves the overlay runs before the
// constraint check: the rule requires size above 5, the body omits
// size, and the declared default 7 satisfies it.
func TestPlanConstraintSeesDefault(t *testing.T) {
	exec, _ := defaultsExecutor(t, "default-size-omitted")
	exec.Libraries["core"].Constraints = map[string][]lang.ConstraintSpec{
		"resource.thing": {{Kind: "predicate", When: "true", Require: "input.size > 5"}},
	}
	_, err := exec.Plan(context.Background())
	require.NoError(t, err)
}

// TestPlanDefaultDoesNotMaskForwardRef proves a field waiting on an
// upstream output is not filled with its default: thing b's size waits
// on a's id, only known after apply, so it must stay pending rather
// than read as 7.
func TestPlanDefaultDoesNotMaskForwardRef(t *testing.T) {
	plan := planTwoThingsWithSizeDefault(t)
	for _, step := range plan.Steps {
		if step.Address != "resource.b" {
			continue
		}
		require.Contains(t, step.UnresolvedInputs, "size")
		require.Equal(t, PendingValue{Refs: []string{"resource.a.id"}}, step.Inputs["size"])
		return
	}
	t.Fatal("no step for resource.b")
}

// TestPlanSeedsDefaultedInputForReferences proves a defaulted input
// joins the upstream node's referenceable attributes: a's size is
// filled with 7 at plan, so b's name reference to it resolves rather
// than waiting for apply.
func TestPlanSeedsDefaultedInputForReferences(t *testing.T) {
	plan := planTwoThingsWithSizeDefault(t)
	for _, step := range plan.Steps {
		if step.Address != "resource.b" {
			continue
		}
		require.Equal(t, int64(7), step.Inputs["name"])
		return
	}
	t.Fatal("no step for resource.b")
}

// planTwoThingsWithSizeDefault plans two thing nodes whose type
// declares size to default to 7: b's name reads a's defaulted size
// input, and b's size reads a's id, an output only known after apply.
type inputOnlyOutput struct {
	ID string
}

type inputOnlyResource struct {
	Name string
	Size int64
}

func (r *inputOnlyResource) Create(context.Context, any) (*inputOnlyOutput, error) {
	return &inputOnlyOutput{ID: "id-" + r.Name}, nil
}

func (*inputOnlyResource) Read(
	_ context.Context, _ any, p Prior[inputOnlyResource, *inputOnlyOutput, any],
) (*inputOnlyOutput, error) {
	return p.Outputs, nil
}

func (r *inputOnlyResource) Update(
	_ context.Context, _ any, _ Prior[inputOnlyResource, *inputOnlyOutput, any],
) (*inputOnlyOutput, error) {
	return &inputOnlyOutput{ID: "id-" + r.Name}, nil
}

func (*inputOnlyResource) Delete(
	context.Context, any, Prior[inputOnlyResource, *inputOnlyOutput, any],
) error {
	return nil
}

func inputOnlyResourceModules() map[string]*Library {
	return map[string]*Library{
		"core": {
			Resources: map[string]ResourceRegistration{
				"thing": MakeResource[inputOnlyResource, *inputOnlyOutput, any](
					testResourceDefinition[inputOnlyResource, *inputOnlyOutput, any](),
				),
			},
		},
	}
}

func planTwoThingsWithSizeDefault(t *testing.T) *Plan {
	t.Helper()
	libs := inputOnlyResourceModules()
	libs["core"].Defaults = map[string][]lang.DefaultSpec{
		"resource.thing": {{Field: "input.size", Value: "7"}},
	}
	src := ubtest.ReadValidFixture(t, "testdata/ub/defaults", "default-forward-refs")
	dag, syntaxSource := syntaxDAGAndBody(t, src, libs)
	exec := &Executor{
		DAG:          dag,
		SyntaxSource: syntaxSource,
		Libraries:    libs,
		Store:        newStateStore(t),
		Factory:      state.FactoryInfo{Name: "t", Version: "v0", ContentRevision: "c0"},
	}
	plan, err := exec.Plan(context.Background())
	require.NoError(t, err)
	return plan
}

// TestApplyFillsDeclaredDefaults proves the apply-side evaluation fills
// defaults too: the created resource decodes size 7 and echoes it into
// its outputs, and the state entry records the defaulted input.
func TestApplyFillsDeclaredDefaults(t *testing.T) {
	exec, store := defaultsExecutor(t, "default-size-omitted")
	_, err := planAndApply(exec)
	require.NoError(t, err)

	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	require.Len(t, snap.Entries, 1)
	// The snapshot has been through the store's JSON encoding, which
	// reads numbers back as float64, so compare numerically.
	require.EqualValues(t, 7, snap.Entries[0].Inputs["size"])
	require.EqualValues(t, 7, snap.Entries[0].Outputs["size"])
}

func TestCompositeInputDefaults(t *testing.T) {
	for _, tt := range []struct {
		fixture string
		address string
		url     string
		size    int64
		pending bool
	}{
		{fixture: "composite-default-omitted", url: "https://example.invalid/crds", size: 7},
		{fixture: "composite-default-explicit", url: "", size: 0},
		{fixture: "composite-default-pending", url: "fake-seed", size: 7, pending: true},
		{
			fixture: "composite-default-foreach", address: "resource.example['one']",
			url: "https://example.invalid/crds", size: 7,
		},
	} {
		t.Run(tt.fixture, func(t *testing.T) {
			address := tt.address
			if address == "" {
				address = "resource.example"
			}
			libs := resourceModules(&resourceCounters{})
			composite := syntaxResourceComposite(t, "example",
				ubtest.ReadValidFixture(t, "testdata/ub/defaults", "composite-default-body"))
			composite.Libraries = map[string]*Library{"core": libs["core"]}
			libs["lib"] = &Library{ResourceComposites: map[string]*CompositeType{
				"example": composite,
			}}
			store := newStateStore(t)
			exec := executorTestExecutor(t,
				ubtest.ReadValidFixture(t, "testdata/ub/defaults", tt.fixture), libs, store,
				state.FactoryInfo{Name: "test", Version: "v0", ContentRevision: "c0"})
			want := map[string]any{
				"base-url-crds": tt.url, "size": tt.size, "enabled": true,
				"tags": map[string]any{"env": "dev"}, "zones": []any{"one", "two"},
				"profile": "dev",
			}
			if tt.fixture == "composite-default-explicit" {
				want["enabled"] = false
				want["tags"] = map[string]any{}
				want["zones"] = []any{}
				want["profile"] = nil
			}
			plan, err := exec.Plan(t.Context())
			require.NoError(t, err)
			step := findStep(t, plan, address)
			planned := cloneMap(want)
			if tt.pending {
				planned["base-url-crds"] = PendingValue{Refs: []string{"resource.seed.id"}}
				require.Equal(t, map[string][]string{
					"base-url-crds": {"resource.seed.id"},
				}, step.UnresolvedInputs)
			}
			require.Equal(t, planned, step.Inputs)
			result, err := planAndApplyExisting(exec, plan)
			require.NoError(t, err)
			require.Equal(t, want, result.Outputs["inputs"])
			snapshot, err := store.Current(t.Context())
			require.NoError(t, err)
			entry := snapshot.Find(address)
			require.NotNil(t, entry)
			require.Equal(t, want, entry.Inputs)
			plan, err = exec.Plan(t.Context())
			require.NoError(t, err)
			require.Equal(t, DecisionNoOp,
				findStep(t, plan, address+"/resource.result").Decision)
		})
	}
}

func TestCompositeInputDefaultError(t *testing.T) {
	libs := resourceModules(&resourceCounters{})
	composite := syntaxResourceComposite(t, "example",
		ubtest.ReadInvalidFixture(t, "testdata/ub/defaults", "composite-default-error-body"))
	composite.Libraries = map[string]*Library{"core": libs["core"]}
	libs["lib"] = &Library{ResourceComposites: map[string]*CompositeType{"example": composite}}
	exec := executorTestExecutor(t,
		ubtest.ReadValidFixture(t, "testdata/ub/defaults", "composite-default-omitted"),
		libs, newStateStore(t), state.FactoryInfo{Name: "test"})
	_, err := exec.Plan(t.Context())
	require.ErrorContains(t, err, `composite resource.example: input "size": default`)
	require.ErrorContains(t, err, "division by zero")
}

func TestSquashTagConsistencyAcrossParseDecodeAndDefaults(t *testing.T) {
	type ExportedBase struct {
		Region  string  `ub:"region,omitempty"`
		Profile *string `ub:"profile"`
	}
	type hiddenBase struct {
		Token *string `ub:"api-token,sensitive"`
	}
	type input struct {
		ExportedBase `ub:",squash"`
		hiddenBase   `ub:",squash"`
		Name         string `ub:"name,omitempty"`
		Ignored      string `ub:"-"`
	}

	inputType := reflect.TypeFor[input]()
	for i := range inputType.NumField() {
		field := inputType.Field(i)
		wantSquash := field.Name == "ExportedBase" || field.Name == "hiddenBase"
		tag := ub.ParseTag(field.Tag.Get("ub"))
		require.Equal(t, wantSquash, tag.Squash, "field %s", field.Name)
		require.Equal(t, wantSquash, defaultFieldSquashed(field), "field %s", field.Name)
	}

	regionType, ok := defaultFieldType(inputType, []string{"region"})
	require.True(t, ok)
	require.Equal(t, reflect.TypeFor[string](), regionType)

	profileType, ok := defaultFieldType(inputType, []string{"profile"})
	require.True(t, ok)
	require.Equal(t, reflect.TypeFor[*string](), profileType)
	require.True(t, nullableDefaultFieldType(profileType))

	tokenType, ok := defaultFieldType(inputType, []string{"api-token"})
	require.True(t, ok)
	require.Equal(t, reflect.TypeFor[*string](), tokenType)
	require.True(t, nullableDefaultFieldType(tokenType))

	var decoded input
	require.NoError(t, Decode(&decoded, map[string]any{
		"region":    "us-west-2",
		"profile":   "dev",
		"api-token": "secret",
		"name":      "app",
	}))
	require.Equal(t, "us-west-2", decoded.Region)
	require.NotNil(t, decoded.Profile)
	require.Equal(t, "dev", *decoded.Profile)
	require.NotNil(t, decoded.Token)
	require.Equal(t, "secret", *decoded.Token)
	require.Equal(t, "app", decoded.Name)
}
