package runtime

import (
	"context"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

type configurationLookup struct{}

func configurationScopeFixture(t testing.TB, name string) string {
	t.Helper()
	return ubtest.ReadFixture(t, filepath.Join("testdata/ub/configuration-scope/valid", name))
}

func (*configurationLookup) Run(_ context.Context, config any) (*configEchoOutput, error) {
	return &configEchoOutput{Endpoint: endpointOf(config)}, nil
}

func (*configurationLookup) Read(_ context.Context, config any) (*configEchoOutput, error) {
	return &configEchoOutput{Endpoint: endpointOf(config)}, nil
}

func configurationScopeLibrary(t *testing.T, category Category, nested bool) *Library {
	t.Helper()
	libs := configuredLibraries()
	libs["fix"].Actions = map[string]ActionRegistration{
		"config-echo": MakeAction[configurationLookup, *configEchoOutput, any](),
	}
	libs["fix"].DataSources = map[string]DataSourceRegistration{
		"config-echo": MakeDataSource[configurationLookup, *configEchoOutput, any](),
	}
	block := configurationCategoryBlock(category)
	body := fmt.Sprintf(configurationScopeFixture(t, "body.ub.tmpl"), block, category)
	composite := syntaxComposite(t, "app", category, body)
	composite.Libraries = libs
	library := &Library{}
	library.AddComposite(composite)
	if !nested {
		return library
	}
	outerBody := fmt.Sprintf(configurationScopeFixture(t, "outer.ub.tmpl"), block, category)
	outer := syntaxComposite(t, "app", category, outerBody)
	outer.Libraries = map[string]*Library{"inner": library}
	result := &Library{}
	result.AddComposite(outer)
	return result
}

func configurationCategoryBlock(category Category) string {
	switch category {
	case NodeResource:
		return "resources"
	case NodeDataSource:
		return "data-sources"
	default:
		return "actions"
	}
}

func scopedConfigurationExecutor(
	t *testing.T, source string, libs map[string]*Library,
) *Executor {
	t.Helper()
	exec := configurationTestExecutor(t, source, libs)
	exec.Store = newStateStore(t)
	exec.Factory = state.FactoryInfo{Name: "config-scopes", Version: "v0", ContentRevision: "c0"}
	return exec
}

func TestCompositeConfigurationUsesEnclosingScope(t *testing.T) {
	for _, category := range []Category{NodeResource, NodeDataSource, NodeAction} {
		for _, nested := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/nested=%t", category, nested), func(t *testing.T) {
				libs := configuredLibraries()
				libs["wrapper"] = configurationScopeLibrary(t, category, nested)
				source := fmt.Sprintf(configurationScopeFixture(t, "factory.ub.tmpl"),
					configurationCategoryBlock(category), category, category)
				exec := scopedConfigurationExecutor(t, source, libs)
				exec.Inputs = map[string]any{"endpoint": "ROOT"}
				result, err := planAndApply(exec)
				require.NoError(t, err)
				require.Equal(t, map[string]any{"a": "A", "b": "B"}, result.Outputs)
			})
		}
	}
}

func TestNewEvalScopeSeparatesBodyEnvironments(t *testing.T) {
	rootBody := syntaxFactoryBody(t, configurationScopeFixture(t, "root-locals.ub"))
	child := syntaxResourceComposite(t, "app", configurationScopeFixture(t, "child-locals.ub"))
	childLibs := map[string]*Library{"child": {}}
	boundary := &Node{CompositeSyntaxBody: child.SyntaxBody, Libraries: childLibs}
	exec := &Executor{Libraries: map[string]*Library{"root": {}}, SyntaxSource: &rootBody}

	root, err := exec.newEvalScope(nil, map[string]any{"endpoint": "ROOT"})
	require.NoError(t, err)
	first, err := exec.newEvalScope(boundary, map[string]any{"endpoint": "A"})
	require.NoError(t, err)
	second, err := exec.newEvalScope(boundary, map[string]any{"endpoint": "B"})
	require.NoError(t, err)
	require.Equal(t, exec.Libraries, root.Libraries)
	require.Equal(t, childLibs, first.Libraries)
	require.Equal(t, childLibs, second.Libraries)

	expression, err := lang.ParseExpr("local", []byte("local.endpoint"))
	require.NoError(t, err)
	for _, scope := range []*EvalContext{first, second} {
		value, err := Eval(expression, scope)
		require.NoError(t, err)
		require.Equal(t, scope.Inputs["endpoint"], value)
	}
	first.Resources["private"] = map[string]any{"id": "A"}
	require.Empty(t, root.Resources)
	require.Empty(t, second.Resources)
}

func TestConcurrentPlansKeepTheirOwnConfiguration(t *testing.T) {
	blocked := make(chan struct{})
	release := make(chan struct{})
	var sequence, calls atomic.Int64
	libs := configuredLibraries()
	libs["fix"].Functions = map[string]FunctionType{
		"next": {Func: func([]any) (any, error) {
			return fmt.Sprintf("endpoint-%d", sequence.Add(1)), nil
		}},
		"barrier": {Func: func([]any) (any, error) {
			if calls.Add(1) == 1 {
				close(blocked)
				<-release
			}
			return "same", nil
		}},
	}
	exec := scopedConfigurationExecutor(t, configurationScopeFixture(t, "concurrent-plans.ub"), libs)
	type result struct {
		plan *Plan
		err  error
	}
	finished := make(chan result, 1)
	go func() {
		plan, err := exec.Plan(context.Background())
		finished <- result{plan: plan, err: err}
	}()
	<-blocked
	second, secondErr := exec.Plan(context.Background())
	close(release)
	first := <-finished
	require.NoError(t, secondErr)
	require.NoError(t, first.err)
	for _, tt := range []struct {
		plan *Plan
		want string
	}{{first.plan, "endpoint-1"}, {second, "endpoint-2"}} {
		var configurations []map[string]any
		for _, step := range tt.plan.Steps {
			if step.Kind == NodeResource {
				cfgMap, err := step.Configuration.PublicMap()
				require.NoError(t, err)
				configurations = append(configurations, cfgMap)
			}
		}
		require.Equal(t, []map[string]any{{"endpoint": tt.want}}, configurations)
	}
}

func TestExecutorReevaluatesConfigurationAfterFailure(t *testing.T) {
	for _, operation := range []string{"plan", "apply", "refresh"} {
		t.Run(operation, func(t *testing.T) {
			var reads []string
			libs := configuredLibrariesRecording(&reads, nil)
			source := ubtest.ReadValidFixture(t, "testdata/ub/apply-configuration", "direct-config")
			exec := scopedConfigurationExecutor(t, source, libs)
			valid := map[string]any{"fix-config": map[string]any{"endpoint": "first"}}
			exec.Inputs = valid
			applyOnce(t, exec)
			plan, err := exec.Plan(context.Background())
			require.NoError(t, err)
			body, err := EncodePlan(plan)
			require.NoError(t, err)
			saved, err := DecodePlan(body)
			require.NoError(t, err)
			invoke := func(ctx context.Context) error {
				switch operation {
				case "plan":
					_, err := exec.Plan(ctx)
					return err
				case "apply":
					_, err := exec.ApplyPlan(ctx, saved)
					return err
				default:
					_, err := exec.Refresh(ctx)
					return err
				}
			}
			exec.Inputs = map[string]any{"fix-config": map[string]any{"endpoint": int64(7)}}
			require.Error(t, invoke(context.Background()))
			exec.Inputs = valid
			require.NoError(t, invoke(context.Background()))
			if operation == "apply" {
				plan, err = exec.Plan(context.Background())
				require.NoError(t, err)
				body, err = EncodePlan(plan)
				require.NoError(t, err)
				saved, err = DecodePlan(body)
				require.NoError(t, err)
			}
			canceled, cancel := context.WithCancel(context.Background())
			cancel()
			require.ErrorIs(t, invoke(canceled), context.Canceled)
			require.NoError(t, invoke(context.Background()))
			if operation != "apply" {
				reads = nil
				exec.Inputs = map[string]any{"fix-config": map[string]any{"endpoint": "fresh"}}
				require.NoError(t, invoke(context.Background()))
				require.Equal(t, []string{"fresh"}, reads)
			}
		})
	}
}
