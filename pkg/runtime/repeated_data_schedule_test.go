package runtime

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

func TestPlanSchedulesNextRepeatedDataReadWhenSlotOpens(t *testing.T) {
	src := ubtest.ReadValidFixture(t, "testdata/ub/repeated-data", "normal")
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		startedAt := map[string]time.Duration{}
		start := time.Now()
		read := func(ctx context.Context, key string) (any, error) {
			mu.Lock()
			startedAt[key] = time.Since(start)
			mu.Unlock()
			delay := time.Second
			if key == "a" || key == "c" {
				delay = 10 * time.Second
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(delay):
				return map[string]any{"value": key}, nil
			}
		}
		libs := dataPlanModules(nil, nil)
		libs["core"].DataSources["dial"] = MakeDataSourceWith[dialDataSource, any, any](
			func() *dialDataSource { return &dialDataSource{read: read} },
		)
		exec := planTestExecutor(t, src, libs, newStateStore(t), state.FactoryInfo{Name: "test"})
		exec.Parallelism = 2
		exec.Inputs = map[string]any{
			"items": map[string]any{"a": "1", "b": "2", "c": "3", "d": "4"},
		}
		plan, err := exec.Plan(t.Context())
		require.NoError(t, err)
		require.Equal(t, 11*time.Second, time.Since(start))

		assert.Equal(t, time.Duration(0), startedAt["a"])
		assert.Equal(t, time.Duration(0), startedAt["b"])
		assert.Equal(t, time.Second, startedAt["c"])
		assert.Equal(t, 10*time.Second, startedAt["d"])

		var addrs []string
		for _, step := range plan.Steps {
			if step.Kind == NodeDataSource {
				addrs = append(addrs, step.Address)
			}
		}
		assert.Equal(t, []string{
			"data-source.item['a']",
			"data-source.item['b']",
			"data-source.item['c']",
			"data-source.item['d']",
		}, addrs)
	})
}
