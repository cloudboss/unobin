package runtime

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

func TestSharedLockRunsEveryWaiterInOrder(t *testing.T) {
	ubtest.Run(t, "testdata/ub/shared-lock", func(_ string, src []byte) (string, []string) {
		var track concurrencyTracker
		info := state.FactoryInfo{Name: "test", Version: "v0", ContentRevision: "c0"}
		exec := planTestExecutor(t, string(src), slowActionModules(&track), newStateStore(t), info)
		events := make(chan ApplyEvent, 32)
		exec.Events = events
		exec.Parallelism = 4
		applyOnce(t, exec)
		close(events)
		var got strings.Builder
		for event := range events {
			if event.Stage == StageStart || event.Stage == StageDone {
				fmt.Fprintln(&got, event.Address, event.Stage)
			}
		}
		require.Equal(t, int64(1), track.peak.Load())
		return got.String(), nil
	})
}
