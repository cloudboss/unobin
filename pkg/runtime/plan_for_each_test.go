package runtime

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

func TestRepeatedResourceDomain(t *testing.T) {
	const dir = "testdata/ub/instance-domain/valid"
	ubtest.Run(t, dir, func(name string, src []byte) (string, []string) {
		libs := dataPlanModules(nil, nil)
		libs["core"].Actions = testModules()["core"].Actions
		info := state.FactoryInfo{Name: "test", Version: "v0", ContentRevision: "c0"}
		exec := planTestExecutor(t, string(src), libs, newStateStore(t), info)
		items := map[string]any{"a": "one", "b": "two"}
		exec.Inputs = map[string]any{"items": items}
		exec.Parallelism = 1
		applyOnce(t, exec)
		exec.Parallelism = 0
		switch name {
		case "empty":
			clear(items)
		case "empty-key":
			items = map[string]any{"": "zero"}
		case "paired-actions":
			items["a"] = "changed"
		default:
			delete(items, "b")
		}
		exec.Inputs = map[string]any{"items": items}
		plan, err := exec.Plan(t.Context())
		require.NoError(t, err)
		var got strings.Builder
		for _, step := range plan.Steps {
			fmt.Fprintln(&got, step.Address, step.Decision, step.Inputs)
		}
		result, err := planAndApplyExisting(exec, plan)
		require.NoError(t, err)
		fmt.Fprintln(&got, result.Outputs, result.Actions)
		next, err := exec.Plan(t.Context())
		require.NoError(t, err)
		for _, step := range next.Steps {
			fmt.Fprintln(&got, step.Address, step.Decision)
		}
		return got.String(), nil
	})
}

func countingInstancesLibrary(evals *int64) map[string]*Library {
	return map[string]*Library{
		"core": {
			Name: "core",
			Resources: map[string]ResourceRegistration{
				"subnet": MakeResource[subnetLike, *subnetLikeOutput, any](
					testResourceDefinition[subnetLike, *subnetLikeOutput, any](),
				),
			},
			Functions: map[string]FunctionType{
				"instances": MakeFunc("instances", "Counts evaluations.",
					func() (any, error) {
						atomic.AddInt64(evals, 1)
						return map[string]any{"a": "one", "b": "two", "c": "three"}, nil
					}),
			},
		},
	}
}

// A composite call's @for-each iterable evaluates once per run; each
// instance's scope reuses that evaluation.
func TestForEachCompositeIterableEvaluatesOncePerRun(t *testing.T) {
	inner := syntaxResourceComposite(t, "inner",
		ubtest.ReadValidFixture(t, "testdata/ub/plan-for-each", "composite-body"))
	var evals int64
	libs := countingInstancesLibrary(&evals)
	inner.Libraries = map[string]*Library{"core": libs["core"]}
	libs["w"] = &Library{
		Name: "w",
		ResourceComposites: map[string]*CompositeType{
			"inner": inner,
		},
	}
	dag, syntaxSource := syntaxDAGAndBody(t,
		ubtest.ReadValidFixture(t, "testdata/ub/plan-for-each", "composite-call"), libs)
	exec := &Executor{
		DAG:          dag,
		SyntaxSource: syntaxSource,
		Libraries:    libs,
		Store:        newStateStore(t),
		Factory:      state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"},
	}
	plan, err := exec.Plan(context.Background())
	require.NoError(t, err)
	var boundaries []string
	for _, s := range plan.Steps {
		if s.Composite {
			boundaries = append(boundaries, s.Address)
		}
	}
	require.ElementsMatch(t, []string{
		"resource.x['a']",
		"resource.x['b']",
		"resource.x['c']",
	}, boundaries)
	require.Equal(t, int64(1), atomic.LoadInt64(&evals))
}

// A leaf's @for-each iterable evaluates once per run: once during plan
// and once during apply, no matter how many instances it fans into.
func TestForEachLeafIterableEvaluatesOncePerRun(t *testing.T) {
	var evals int64
	libs := countingInstancesLibrary(&evals)
	dag, syntaxSource := syntaxDAGAndBody(t,
		ubtest.ReadValidFixture(t, "testdata/ub/plan-for-each", "leaf-call"), libs)
	exec := &Executor{
		DAG:          dag,
		SyntaxSource: syntaxSource,
		Libraries:    libs,
		Store:        newStateStore(t),
		Factory:      state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"},
	}
	_, err := planAndApply(exec)
	require.NoError(t, err)
	require.Equal(t, int64(2), atomic.LoadInt64(&evals))
}
