package runtime

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func BenchmarkSharedLock(b *testing.B) {
	for _, n := range []int{16, 512, 1024} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			pf, dag := schedulerBenchmarkPlan(n, "independent")
			for _, node := range dag.Nodes {
				node.LockName = "shared"
			}
			benchmarkApplyScheduler(b, pf, dag)
		})
	}
}

func BenchmarkRepeatedValues(b *testing.B) {
	for _, n := range []int{16, 512, 1024} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			keys := make([]string, n)
			want := make(map[string]any, n)
			for i := range keys {
				keys[i] = fmt.Sprintf("item%04d", i)
				want[keys[i]] = map[string]any{"id": keys[i]}
			}
			var scope *EvalContext
			b.ReportAllocs()
			for b.Loop() {
				scope = &EvalContext{Resources: map[string]any{}}
				for _, key := range keys {
					err := seedScopeValue(scope, NodeResource, "resource.item", key, want[key])
					if err != nil {
						b.Fatal(err)
					}
				}
			}
			require.Equal(b, want, scope.Resources["item"])
			got, err := scope.valueRoots[string(NodeResource)].display()
			require.NoError(b, err)
			require.Equal(b, scope.Resources, got)
		})
	}
}
