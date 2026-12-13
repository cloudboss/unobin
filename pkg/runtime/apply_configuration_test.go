package runtime

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
	"github.com/cloudboss/unobin/pkg/sdk/cfg"
	"github.com/cloudboss/unobin/pkg/sdk/state"
	"github.com/cloudboss/unobin/pkg/typecheck"
)

type endpointConfiguration struct {
	Endpoint *cfg.String
}

type requiredEndpointConfiguration struct {
	Endpoint cfg.String
}

type runtimePlainConfiguration struct {
	Endpoint string
}

type runtimeReferenceConfiguration struct {
	Tags  map[string]string
	Items []string
}

type runtimeNullableConfiguration struct {
	Profile *string
}

type echoResource struct {
	Value string
}

type echoResourceOutput struct {
	Value string
	ID    string
}

func (r *echoResource) Create(_ context.Context, _ any) (*echoResourceOutput, error) {
	return &echoResourceOutput{Value: r.Value, ID: "id-" + r.Value}, nil
}
func (r *echoResource) Read(
	_ context.Context, _ any, prior Prior[echoResource, *echoResourceOutput, any],
) (*echoResourceOutput, error) {
	return prior.Outputs, nil
}
func (r *echoResource) Update(
	_ context.Context, _ any, _ Prior[echoResource, *echoResourceOutput, any],
) (*echoResourceOutput, error) {
	return &echoResourceOutput{Value: r.Value, ID: "id-" + r.Value}, nil
}
func (r *echoResource) Delete(
	_ context.Context, _ any, _ Prior[echoResource, *echoResourceOutput, any],
) error {
	return nil
}

func echoResourceDefinition() ResourceDefinition[echoResource, *echoResourceOutput, any] {
	return ResourceDefinition[echoResource, *echoResourceOutput, any]{
		SchemaVersion: 1,
		Replace: Replacement[echoResource, *echoResourceOutput, any]{
			Fields: []AnyInputField[echoResource]{
				InputField(func(input *echoResource) *string { return &input.Value }),
			},
		},
	}
}

type configEchoResource struct {
	readSeen   *[]string
	deleteSeen *[]string
}

type configEchoOutput struct {
	Endpoint string
}

func endpointOf(c any) string {
	switch conf := c.(type) {
	case *endpointConfiguration:
		if conf == nil || conf.Endpoint == nil {
			return ""
		}
		return conf.Endpoint.Value
	case *requiredEndpointConfiguration:
		if conf == nil {
			return ""
		}
		return conf.Endpoint.Value
	case *runtimePlainConfiguration:
		if conf == nil {
			return ""
		}
		return conf.Endpoint
	default:
		return ""
	}
}

func (r *configEchoResource) Create(_ context.Context, c any) (*configEchoOutput, error) {
	return &configEchoOutput{Endpoint: endpointOf(c)}, nil
}
func (r *configEchoResource) Read(
	_ context.Context, c any, prior Prior[configEchoResource, *configEchoOutput, any],
) (*configEchoOutput, error) {
	if r.readSeen != nil {
		*r.readSeen = append(*r.readSeen, endpointOf(c))
	}
	return prior.Outputs, nil
}
func (r *configEchoResource) Update(
	_ context.Context, c any, _ Prior[configEchoResource, *configEchoOutput, any],
) (*configEchoOutput, error) {
	return &configEchoOutput{Endpoint: endpointOf(c)}, nil
}
func (r *configEchoResource) Delete(
	_ context.Context, c any, _ Prior[configEchoResource, *configEchoOutput, any],
) error {
	if r.deleteSeen != nil {
		*r.deleteSeen = append(*r.deleteSeen, endpointOf(c))
	}
	return nil
}

func configuredLibraries() map[string]*Library {
	return configuredLibrariesRecording(nil, nil)
}

func configuredLibrariesRecording(readSeen, deleteSeen *[]string) map[string]*Library {
	return configuredLibrariesWithConfig(
		func() any { return &endpointConfiguration{} }, readSeen, deleteSeen)
}

func requiredConfiguredLibraries() map[string]*Library {
	return configuredLibrariesWithConfig(
		func() any { return &requiredEndpointConfiguration{} }, nil, nil)
}

func plainConfiguredLibraries(schema *LibrarySchema) map[string]*Library {
	libs := configuredLibrariesWithConfig(
		func() any { return &runtimePlainConfiguration{} }, nil, nil)
	libs["fix"].Schema = schema
	return libs
}

func referenceConfigLibrary(schema *LibrarySchema) *Library {
	return &Library{
		Configuration: &cfg.ConfigurationType[*runtimeReferenceConfiguration]{
			New: func() *runtimeReferenceConfiguration {
				return &runtimeReferenceConfiguration{}
			},
		},
		Schema: schema,
	}
}

func nullableConfigLibrary(schema *LibrarySchema) *Library {
	return &Library{
		Configuration: &cfg.ConfigurationType[*runtimeNullableConfiguration]{
			New: func() *runtimeNullableConfiguration {
				return &runtimeNullableConfiguration{}
			},
		},
		Schema: schema,
	}
}

func referenceConfigSchema(defaultTags string, constrained bool) *LibrarySchema {
	fields := []typecheck.ObjectField{
		{Name: "tags", Type: typecheck.TMap(typecheck.TString()), Defaulted: true},
		{Name: "items", Type: typecheck.TList(typecheck.TString()), Defaulted: true},
	}
	defaults := []lang.DefaultSpec{
		{Field: "input.tags", Value: defaultTags},
		{Field: "input.items", Value: "['a', 'b']"},
	}
	var constraints []lang.ConstraintSpec
	if constrained {
		constraints = []lang.ConstraintSpec{{
			Kind:    "predicate",
			When:    "true",
			Require: "(@core.length(input.tags) >= 1)",
			Message: "tags are required",
		}}
	}
	return &LibrarySchema{
		HasConfiguration:         true,
		ConfigurationFields:      fields,
		ConfigurationDefaults:    defaults,
		ConfigurationConstraints: constraints,
		ConfigurationDigest:      cfg.DigestView(fields, defaults, constraints),
	}
}

func nullableConfigSchema(defaulted bool, constraints []lang.ConstraintSpec) *LibrarySchema {
	fields := []typecheck.ObjectField{{
		Name: "profile", Type: typecheck.TString(), Optional: true, Defaulted: defaulted,
	}}
	var defaults []lang.DefaultSpec
	if defaulted {
		defaults = []lang.DefaultSpec{{Field: "input.profile", Value: "'dev'"}}
	}
	return &LibrarySchema{
		HasConfiguration:         true,
		ConfigurationFields:      fields,
		ConfigurationDefaults:    defaults,
		ConfigurationConstraints: constraints,
		ConfigurationDigest:      cfg.DigestView(fields, defaults, constraints),
	}
}

func plainEndpointSchema(defaulted, constrained bool) *LibrarySchema {
	fields := []typecheck.ObjectField{{Name: "endpoint", Type: typecheck.TString()}}
	var defaults []lang.DefaultSpec
	if defaulted {
		fields[0].Defaulted = true
		defaults = []lang.DefaultSpec{{Field: "input.endpoint", Value: "'https://default.example'"}}
	}
	var constraints []lang.ConstraintSpec
	if constrained {
		constraints = []lang.ConstraintSpec{{
			Kind:    "predicate",
			When:    "true",
			Require: "(@core.length(input.endpoint) >= 1)",
			Message: "endpoint is required",
		}}
	}
	return &LibrarySchema{
		HasConfiguration:         true,
		ConfigurationFields:      fields,
		ConfigurationDefaults:    defaults,
		ConfigurationConstraints: constraints,
		ConfigurationDigest:      cfg.DigestView(fields, defaults, constraints),
	}
}

func configuredLibrariesWithConfig(
	newConfig func() any,
	readSeen, deleteSeen *[]string,
) map[string]*Library {
	return map[string]*Library{
		"base": {
			Name: "base",
			Resources: map[string]ResourceRegistration{
				"echo": MakeResource[echoResource, *echoResourceOutput, any](
					echoResourceDefinition(),
				),
			},
		},
		"fix": {
			Name: "fix",
			Configuration: &cfg.ConfigurationType[any]{
				New: newConfig,
			},
			Resources: map[string]ResourceRegistration{
				"echo": MakeResource[echoResource, *echoResourceOutput, any](
					echoResourceDefinition(),
				),
				"config-echo": MakeResourceWith[configEchoResource, *configEchoOutput, any](
					testResourceDefinition[configEchoResource, *configEchoOutput, any](),
					func() *configEchoResource {
						return &configEchoResource{readSeen: readSeen, deleteSeen: deleteSeen}
					},
				),
			},
		},
	}
}

func configurationTestExecutor(
	t *testing.T,
	src string,
	libs map[string]*Library,
) *Executor {
	t.Helper()
	dag, syntaxSource := syntaxDAGAndBody(t, src, libs)
	return &Executor{DAG: dag, SyntaxSource: syntaxSource, Libraries: libs}
}

func TestApplyEvaluatesLibraryConfigBinding(t *testing.T) {
	libs := configuredLibraries()
	src := ubtest.ReadValidFixture(t, "testdata/ub/apply-configuration", "direct-config")
	exec := configurationTestExecutor(t, src, libs)
	exec.Inputs = map[string]any{
		"fix-config": map[string]any{"endpoint": "https://alias.example"},
	}
	exec.Store = newStateStore(t)
	exec.Factory = state.FactoryInfo{Name: "t", Version: "v0", ContentRevision: "c0"}
	res := applyOnce(t, exec)
	require.Equal(t, "https://alias.example", res.Outputs["got"])
}

func TestRefreshUsesLibraryConfigBinding(t *testing.T) {
	var reads []string
	libs := configuredLibrariesRecording(&reads, nil)
	src := ubtest.ReadValidFixture(t, "testdata/ub/apply-configuration", "direct-config")
	store := newStateStore(t)
	factory := state.FactoryInfo{Name: "t", Version: "v0", ContentRevision: "c0"}
	first := configurationTestExecutor(t, src, libs)
	first.Inputs = map[string]any{
		"fix-config": map[string]any{"endpoint": "https://first.example"},
	}
	first.Store = store
	first.Factory = factory
	applyOnce(t, first)

	reads = nil
	fresh := configurationTestExecutor(t, src, libs)
	fresh.Inputs = map[string]any{
		"fix-config": map[string]any{"endpoint": "https://fresh.example"},
	}
	fresh.Store = store
	fresh.Factory = factory
	_, err := fresh.Refresh(context.Background())
	require.NoError(t, err)
	require.Equal(t, []string{"https://fresh.example"}, reads)
}

func TestApplyEvaluatesDerivedLibraryConfig(t *testing.T) {
	libs := configuredLibraries()
	src := ubtest.ReadValidFixture(t, "testdata/ub/apply-configuration", "derived-config")
	exec := configurationTestExecutor(t, src, libs)
	exec.Store = newStateStore(t)
	exec.Factory = state.FactoryInfo{Name: "t", Version: "v0", ContentRevision: "c0"}
	res := applyOnce(t, exec)
	require.Equal(t, "https://cluster.example", res.Outputs["got"])
}

func TestPlanAppliesLibraryConfigDefaultsBeforeDecode(t *testing.T) {
	libs := plainConfiguredLibraries(plainEndpointSchema(true, false))
	src := ubtest.ReadValidFixture(t, "testdata/ub/apply-configuration", "default-config")
	exec := configurationTestExecutor(t, src, libs)
	exec.Store = newStateStore(t)
	exec.Factory = state.FactoryInfo{Name: "t", Version: "v0", ContentRevision: "c0"}
	res := applyOnce(t, exec)
	require.Equal(t, "https://default.example", res.Outputs["got"])
}

func TestDecodeLibraryConfigAppliesReferenceDefaults(t *testing.T) {
	lib := referenceConfigLibrary(referenceConfigSchema("{ env: 'dev' }", false))

	gotAny, err := decodeLibraryConfig(lib, map[string]any{})

	require.NoError(t, err)
	got := gotAny.(*runtimeReferenceConfiguration)
	require.Equal(t, map[string]string{"env": "dev"}, got.Tags)
	require.Equal(t, []string{"a", "b"}, got.Items)
}

func TestDecodeLibraryConfigKeepsReferenceValues(t *testing.T) {
	lib := referenceConfigLibrary(referenceConfigSchema("{ env: 'dev' }", false))

	gotAny, err := decodeLibraryConfig(lib, map[string]any{
		"tags":  map[string]any{"env": "prod"},
		"items": []any{"x"},
	})

	require.NoError(t, err)
	got := gotAny.(*runtimeReferenceConfiguration)
	require.Equal(t, map[string]string{"env": "prod"}, got.Tags)
	require.Equal(t, []string{"x"}, got.Items)
}

func TestNestedConfigDefaultRequiresParent(t *testing.T) {
	type configuration struct {
		Identity *runtimeNullableConfiguration
	}
	ct := &cfg.ConfigurationType[*configuration]{New: func() *configuration {
		return &configuration{}
	}}
	view, err := cfg.View(ct)
	require.NoError(t, err)
	lib := &Library{
		Configuration: ct,
		Schema: &LibrarySchema{
			HasConfiguration:    true,
			ConfigurationFields: view.Fields,
			ConfigurationDefaults: []lang.DefaultSpec{
				{Field: "input.identity.profile", Value: "'dev'"},
			},
		},
	}
	for _, tc := range []struct {
		name  string
		input map[string]any
		want  *runtimeNullableConfiguration
	}{
		{"omitted parent", map[string]any{}, nil},
		{"null parent", map[string]any{"identity": nil}, nil},
		{"empty parent", map[string]any{"identity": map[string]any{}},
			&runtimeNullableConfiguration{Profile: new("dev")}},
		{"null field", map[string]any{"identity": map[string]any{"profile": nil}},
			&runtimeNullableConfiguration{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := decodeLibraryConfig(lib, tc.input)
			require.NoError(t, err)
			require.Equal(t, &configuration{Identity: tc.want}, got)
		})
	}
}

func TestDecodeLibraryConfigAppliesNullableDefault(t *testing.T) {
	lib := nullableConfigLibrary(nullableConfigSchema(true, nil))

	gotAny, err := decodeLibraryConfig(lib, map[string]any{})

	require.NoError(t, err)
	got := gotAny.(*runtimeNullableConfiguration)
	require.NotNil(t, got.Profile)
	require.Equal(t, "dev", *got.Profile)
}

func TestDecodeLibraryConfigKeepsNullableNull(t *testing.T) {
	lib := nullableConfigLibrary(nullableConfigSchema(true, nil))

	gotAny, err := decodeLibraryConfig(lib, map[string]any{"profile": nil})

	require.NoError(t, err)
	got := gotAny.(*runtimeNullableConfiguration)
	require.Nil(t, got.Profile)
}

func TestDecodeLibraryConfigConstraintsSeeNullableDefault(t *testing.T) {
	constraints := []lang.ConstraintSpec{{
		Kind: "predicate", When: "true", Require: "input.profile != null",
		Message: "profile is required",
	}}
	lib := nullableConfigLibrary(nullableConfigSchema(true, constraints))

	_, err := decodeLibraryConfig(lib, map[string]any{})

	require.NoError(t, err)
}

func TestDecodeLibraryConfigConstraintsSeeNullableNull(t *testing.T) {
	constraints := []lang.ConstraintSpec{{
		Kind: "predicate", When: "true", Require: "input.profile == null",
		Message: "profile must be null",
	}}
	lib := nullableConfigLibrary(nullableConfigSchema(true, constraints))

	_, err := decodeLibraryConfig(lib, map[string]any{"profile": nil})

	require.NoError(t, err)
}

func TestDecodeLibraryConfigKeepsNullPointerWithoutDefault(t *testing.T) {
	lib := nullableConfigLibrary(nullableConfigSchema(false, nil))

	gotAny, err := decodeLibraryConfig(lib, map[string]any{"profile": nil})

	require.NoError(t, err)
	got := gotAny.(*runtimeNullableConfiguration)
	require.Nil(t, got.Profile)
}

func TestDecodeLibraryConfigRejectsNullReferenceValue(t *testing.T) {
	lib := referenceConfigLibrary(referenceConfigSchema("{ env: 'dev' }", false))

	_, err := decodeLibraryConfig(lib, map[string]any{"tags": nil})

	require.Error(t, err)
	require.Contains(t, err.Error(), `field "tags": required but is null`)
}

func TestDecodeLibraryConfigConstraintsSeeReferenceDefaults(t *testing.T) {
	lib := referenceConfigLibrary(referenceConfigSchema("{ env: 'dev' }", true))

	_, err := decodeLibraryConfig(lib, map[string]any{})

	require.NoError(t, err)
}

func TestPlanChecksLibraryConfigConstraints(t *testing.T) {
	libs := plainConfiguredLibraries(plainEndpointSchema(false, true))
	src := ubtest.ReadInvalidFixture(t, "testdata/ub/apply-configuration", "constraint-config")
	exec := configurationTestExecutor(t, src, libs)
	exec.Store = newStateStore(t)
	exec.Factory = state.FactoryInfo{Name: "t", Version: "v0", ContentRevision: "c0"}
	_, err := exec.Plan(context.Background())
	require.Error(t, err)
	require.Contains(t, err.Error(), "library-config.fix")
	require.Contains(t, err.Error(), "endpoint is required")
}

func TestPlanRejectsMissingLibraryConfigField(t *testing.T) {
	libs := plainConfiguredLibraries(plainEndpointSchema(false, false))
	src := ubtest.ReadInvalidFixture(t, "testdata/ub/apply-configuration", "empty-config")
	exec := configurationTestExecutor(t, src, libs)
	exec.Store = newStateStore(t)
	exec.Factory = state.FactoryInfo{Name: "t", Version: "v0", ContentRevision: "c0"}
	_, err := exec.Plan(context.Background())
	require.Error(t, err)
	require.Contains(t, err.Error(), "library-config.fix")
	require.Contains(t, err.Error(), "endpoint")
	require.Contains(t, err.Error(), "required")
}

func TestPlanRejectsUnknownLibraryConfigField(t *testing.T) {
	libs := plainConfiguredLibraries(plainEndpointSchema(false, false))
	src := ubtest.ReadInvalidFixture(t, "testdata/ub/apply-configuration", "unknown-config")
	exec := configurationTestExecutor(t, src, libs)
	exec.Store = newStateStore(t)
	exec.Factory = state.FactoryInfo{Name: "t", Version: "v0", ContentRevision: "c0"}
	_, err := exec.Plan(context.Background())
	require.Error(t, err)
	require.Contains(t, err.Error(), "library-config.fix")
	require.Contains(t, err.Error(), "typo")
}

func TestPlanRejectsWrongLibraryConfigFieldType(t *testing.T) {
	libs := plainConfiguredLibraries(plainEndpointSchema(false, false))
	src := ubtest.ReadInvalidFixture(t, "testdata/ub/apply-configuration", "wrong-type-config")
	exec := configurationTestExecutor(t, src, libs)
	exec.Store = newStateStore(t)
	exec.Factory = state.FactoryInfo{Name: "t", Version: "v0", ContentRevision: "c0"}
	_, err := exec.Plan(context.Background())
	require.Error(t, err)
	require.Contains(t, err.Error(), "library-config.fix")
	require.Contains(t, err.Error(), "endpoint")
	require.Contains(t, err.Error(), "string")
}

func TestRequiredLibraryConfigReportsDecodeError(t *testing.T) {
	src := ubtest.ReadInvalidFixture(t, "testdata/ub/apply-configuration", "required-config-missing")
	libs := requiredConfiguredLibraries()
	exec := configurationTestExecutor(t, src, libs)
	exec.Store = newStateStore(t)
	exec.Factory = state.FactoryInfo{Name: "t", Version: "v0", ContentRevision: "c0"}
	_, err := exec.Plan(context.Background())
	require.Error(t, err)
	require.Contains(t, err.Error(), "library-config.fix")
	require.Contains(t, err.Error(), "endpoint")
}

func TestPlanEvaluatesLibraryConfigFromState(t *testing.T) {
	var seen []string
	libs := configuredLibrariesRecording(&seen, nil)
	src := ubtest.ReadValidFixture(t, "testdata/ub/apply-configuration", "derived-config")
	store := newStateStore(t)
	factory := state.FactoryInfo{Name: "t", Version: "v0", ContentRevision: "c0"}
	first := configurationTestExecutor(t, src, libs)
	first.Store = store
	first.Factory = factory
	applyOnce(t, first)

	seen = nil
	fresh := configurationTestExecutor(t, src, libs)
	fresh.Store = store
	fresh.Factory = factory
	plan, err := fresh.Plan(context.Background())
	require.NoError(t, err)
	require.Equal(t, []string{"https://cluster.example"}, seen)
	require.Equal(t, DecisionNoOp, findStep(t, plan, "resource.app").Decision)
}

type configProbeData struct {
	readSeen *[]string
}

func (d *configProbeData) Read(_ context.Context, c any) (any, error) {
	if d.readSeen != nil {
		*d.readSeen = append(*d.readSeen, endpointOf(c))
	}
	return map[string]any{"value": "v"}, nil
}

func TestDataReadDefersWhileLibraryConfigPending(t *testing.T) {
	var seen []string
	libs := configuredLibrariesRecording(&seen, nil)
	libs["fix"].DataSources = map[string]DataSourceRegistration{
		"probe": MakeDataSourceWith[configProbeData, any, any](
			func() *configProbeData { return &configProbeData{readSeen: &seen} },
		),
	}
	src := ubtest.ReadValidFixture(t, "testdata/ub/apply-configuration", "data-config-pending")
	exec := configurationTestExecutor(t, src, libs)
	exec.Store = newStateStore(t)
	exec.Factory = state.FactoryInfo{Name: "t", Version: "v0", ContentRevision: "c0"}
	plan, err := exec.Plan(context.Background())
	require.NoError(t, err)
	require.Empty(t, seen)
	ds := findStep(t, plan, "data-source.p")
	require.Equal(t, "library-config.fix", ds.DeferredConfig)

	fresh := configurationTestExecutor(t, src, libs)
	fresh.Store = exec.Store
	fresh.Factory = exec.Factory
	_, err = planAndApply(fresh)
	require.NoError(t, err)
	require.Equal(t, []string{"id-https://cluster.example"}, seen)
}

func TestDriftReadSkippedWhileLibraryConfigPending(t *testing.T) {
	var seen []string
	libs := configuredLibrariesRecording(&seen, nil)
	src := ubtest.ReadValidFixture(t, "testdata/ub/apply-configuration", "input-config")
	store := newStateStore(t)
	factory := state.FactoryInfo{Name: "t", Version: "v0", ContentRevision: "c0"}
	first := configurationTestExecutor(t, src, libs)
	first.Inputs = map[string]any{"url": "https://a"}
	first.Store = store
	first.Factory = factory
	applyOnce(t, first)

	seen = nil
	fresh := configurationTestExecutor(t, src, libs)
	fresh.Inputs = map[string]any{"url": "https://b"}
	fresh.Store = store
	fresh.Factory = factory
	plan, err := fresh.Plan(context.Background())
	require.NoError(t, err)
	require.Empty(t, seen)
	step := findStep(t, plan, "resource.app")
	require.Equal(t, "library-config.fix", step.DeferredConfig)
	require.Equal(t, []Decision{DecisionCreate, DecisionNoOp, DecisionUpdate}, step.AllowedDecisions)
	_, err = planAndApplyExisting(fresh, plan)
	require.NoError(t, err)
	require.Equal(t, []string{"id-https://b"}, seen)
}

func TestDestroyComparesPlannedConfiguration(t *testing.T) {
	const root = "testdata/ub/apply-configuration"
	start := ubtest.ReadValidFixture(t, root, "direct-config")
	ubtest.Run(t, "testdata/ub/destroy-config", func(name string, src []byte) (string, []string) {
		var got strings.Builder
		for _, next := range []string{
			"east", "west", "missing", "pending", "direct", "export", "unrecorded", "empty",
		} {
			var reads, deletes []string
			libs := configuredLibrariesRecording(&reads, &deletes)
			var calls int64
			endpoint := "east"
			libs["core"] = dataPlanModules(&endpoint, &calls)["core"]
			store := newStateStore(t)
			info := state.FactoryInfo{Name: "test-stack", ContentRevision: "initial"}
			first := planTestExecutor(t, start, libs, store, info)
			first.Inputs = map[string]any{"fix-config": map[string]any{"endpoint": "origin"}}
			before := applyOnce(t, first)
			info.ContentRevision = "lookup"
			exec := planTestExecutor(t, string(src), libs, store, info)
			exec.Destroy = name == "valid/explicit"
			exec.Parallelism = 1
			plan, err := exec.Plan(t.Context())
			require.NoError(t, err)
			step := findStep(t, plan, "resource.app")
			require.Equal(t, DecisionDestroy, step.Decision)
			historical, err := step.PriorConfiguration.PublicMap()
			require.NoError(t, err)
			planned, err := step.Configuration.PublicMap()
			require.NoError(t, err)
			var pending *state.Projection
			switch next {
			case "export":
				lib := libs["fix"]
				lib.Resources["other"] = lib.Resources["config-echo"]
				step.Binding.Export = "other"
			case "unrecorded":
				extra := *step
				extra.Address = "resource.extra"
				plan.Steps = append(plan.Steps, &extra)
			case "empty":
				exec.Store = newStateStore(t)
				plan.StateRev = ""
			case "missing":
				step.Configuration = nil
			case "pending", "direct":
				pending = &state.Projection{
					Kind:    state.ProjectionPending,
					Allowed: []state.Classification{state.ClassificationPublic},
					Prerequisites: []state.Prerequisite{
						{Address: "data-source.target", View: "desired"},
					},
				}
			default:
				endpoint = next
			}
			var applyErr error
			if next == "direct" {
				encoded, err := EncodePlan(plan)
				require.NoError(t, err)
				file, err := DecodePlan(encoded)
				require.NoError(t, err)
				for i := range file.Steps {
					if file.Steps[i].Address == step.Address {
						file.Steps[i].Configuration = pending
					}
				}
				_, applyErr = exec.ApplyPlan(t.Context(), file)
			} else {
				if next == "pending" {
					step.Configuration = pending
				}
				_, applyErr = planAndApplyExisting(exec, plan)
			}
			fmt.Fprintln(&got, next, historical, planned, reads, deletes)
			if next == "empty" {
				_, err := exec.Store.CurrentRev(t.Context())
				require.ErrorIs(t, err, state.ErrNoCurrent)
				fmt.Fprintln(&got, applyErr)
				continue
			}
			snap, err := store.Current(t.Context())
			require.NoError(t, err)
			if applyErr != nil {
				rev, err := store.CurrentRev(t.Context())
				require.NoError(t, err)
				require.Equal(t, before.WrittenRev, rev)
			}
			fmt.Fprintln(&got, "retained", snap.Find("resource.app") != nil, applyErr)
		}
		return got.String(), nil
	})
}

func TestDestroyAcceptsTemporaryCredentialRotation(t *testing.T) {
	h := &npHarness{}
	store := newStateStore(t)
	exec := buildNPExecutor(
		t, "consumers", newNPLibraries(h, "1.2"), store,
		map[string]any{"region": "east"}, "data-source.session",
	)
	applyOnce(t, exec)
	exec.Destroy = true
	plan, err := exec.Plan(t.Context())
	require.NoError(t, err)
	step := findStep(t, plan, "resource.item")
	planned, err := step.Configuration.PublicMap()
	require.NoError(t, err)
	encoded, err := EncodePlan(plan)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "secret-")
	_, err = planAndApplyExisting(exec, plan)
	require.NoError(t, err)
	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	require.Empty(t, snap.Entries)
	var got strings.Builder
	fmt.Fprintln(&got, planned)
	fmt.Fprintln(&got, "reads", h.resourceReadConfigs)
	fmt.Fprintln(&got, "deletes", h.resourceDeleteConfigs)
	require.Equal(t, ubtest.ReadFixture(t, "testdata/destroy-token.txt"), got.String())
}

func TestDestroyUsesLibraryConfigFromState(t *testing.T) {
	var deletes []string
	libs := configuredLibrariesRecording(nil, &deletes)
	src := ubtest.ReadValidFixture(t, "testdata/ub/apply-configuration", "derived-config")
	store := newStateStore(t)
	factory := state.FactoryInfo{Name: "t", Version: "v0", ContentRevision: "c0"}
	first := configurationTestExecutor(t, src, libs)
	first.Store = store
	first.Factory = factory
	applyOnce(t, first)

	down := configurationTestExecutor(t, src, libs)
	down.Store = store
	down.Factory = factory
	down.Destroy = true
	_, err := planAndApply(down)
	require.NoError(t, err)
	require.Equal(t, []string{"https://cluster.example"}, deletes)
}

func TestRefreshUsesLibraryConfigFromState(t *testing.T) {
	var reads []string
	libs := configuredLibrariesRecording(&reads, nil)
	src := ubtest.ReadValidFixture(t, "testdata/ub/apply-configuration", "derived-config")
	store := newStateStore(t)
	factory := state.FactoryInfo{Name: "t", Version: "v0", ContentRevision: "c0"}
	first := configurationTestExecutor(t, src, libs)
	first.Store = store
	first.Factory = factory
	applyOnce(t, first)

	reads = nil
	fresh := configurationTestExecutor(t, src, libs)
	fresh.Store = store
	fresh.Factory = factory
	_, err := fresh.Refresh(context.Background())
	require.NoError(t, err)
	require.Equal(t, []string{"https://cluster.example"}, reads)
}

func TestSyntaxValidationRejectsOldConfigurationMeta(t *testing.T) {
	src := ubtest.ReadFixture(t,
		"testdata/ub/apply-configuration/invalid/old-configuration-meta.ub")
	f, err := syntax.ParseSource("factory.ub", []byte(src))
	require.NoError(t, err)
	errs := syntax.ValidateFile(f)
	require.Error(t, errs.Err())
	require.Contains(t, errs.Err().Error(), `meta key "@configuration" is not allowed`)
}
