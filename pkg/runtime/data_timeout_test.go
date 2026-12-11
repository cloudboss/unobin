package runtime

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

type slowDataOutput struct {
	Value string `ub:"value"`
}

type slowDataSource struct {
	canceled chan struct{}
}

func (d *slowDataSource) Read(ctx context.Context, _ NoConfig) (*slowDataOutput, error) {
	<-ctx.Done()
	close(d.canceled)
	return nil, ctx.Err()
}

func TestDataSourceTimeoutCancelsUnderlyingRead(t *testing.T) {
	canceled := make(chan struct{})
	ds := MakeDataSourceWith[slowDataSource, *slowDataOutput, NoConfig](func() *slowDataSource {
		return &slowDataSource{canceled: canceled}
	})
	libs := map[string]*Library{
		"demo": LibraryWithPath(&Library{
			DataSources: map[string]DataSourceRegistration{"slow": ds},
		}, "example.com/demo"),
	}
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}
	src := ubtest.ReadValidFixture(t, "testdata/ub/apply-timeout", "data-source-timeout-cancel")
	exec := applyPlanTestExecutor(t, src, libs, store, stack)
	pf := &PlanFile{
		FormatVersion: PlanFormatVersion,
		Stack:         "prod",
		Factory: FactoryRef{
			Name:            stack.Name,
			Version:         stack.Version,
			ContentRevision: stack.ContentRevision,
		},
		Steps: []PlanStep{{
			Address:  "data-source.d",
			Kind:     NodeDataSource,
			Binding:  &state.Binding{Alias: "demo", LibraryPath: "example.com/demo", Export: "slow"},
			Decision: DecisionRead,
			Inputs:   map[string]any{},
		}},
	}
	_, err := exec.ApplyPlan(context.Background(), pf)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	select {
	case <-canceled:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("underlying data source context was not canceled on @timeout")
	}
}
