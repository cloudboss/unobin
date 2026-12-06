package runtime

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

type drainTrackerResource struct {
	Name  string
	Delay int64 `ub:"delay-ms"`
	runs  *atomic.Int64
}

func (r *drainTrackerResource) Create(ctx context.Context, _ any) (*slowResourceOutput, error) {
	r.runs.Add(1)
	select {
	case <-time.After(time.Duration(r.Delay) * time.Millisecond):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return &slowResourceOutput{Name: r.Name}, nil
}

func (r *drainTrackerResource) Read(
	_ context.Context, _ any, _ Prior[drainTrackerResource, *slowResourceOutput, any],
) (*slowResourceOutput, error) {
	return nil, ErrNotFound
}
func (r *drainTrackerResource) Update(
	_ context.Context, _ any, _ Prior[drainTrackerResource, *slowResourceOutput, any],
) (*slowResourceOutput, error) {
	return &slowResourceOutput{Name: r.Name}, nil
}
func (r *drainTrackerResource) Delete(
	_ context.Context, _ any, _ Prior[drainTrackerResource, *slowResourceOutput, any],
) error {
	return nil
}

func drainTrackerRegistration(runs *atomic.Int64) ResourceRegistration {
	return MakeResourceWith[drainTrackerResource, *slowResourceOutput, any](
		testResourceDefinition[drainTrackerResource, *slowResourceOutput, any](),
		func() *drainTrackerResource { return &drainTrackerResource{runs: runs} },
	)
}

func TestApplyScheduleDrainStopsDispatchAndKeepsInflight(t *testing.T) {
	var runs atomic.Int64
	libs := map[string]*Library{
		"slow": {
			Name: "slow",
			Resources: map[string]ResourceRegistration{
				"r": drainTrackerRegistration(&runs),
			},
		},
	}
	dag, syntaxSource := syntaxDAGAndBody(t,
		ubtest.ReadValidFixture(t, "testdata/ub/apply-drain", "inflight"), libs)

	drain := make(chan struct{})
	exec := &Executor{
		DAG:          dag,
		SyntaxSource: syntaxSource,
		Libraries:    libs,
		Store:        newStateStore(t),
		Factory:      state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"},
		Parallelism:  2,
		Drain:        drain,
	}
	go func() {
		time.Sleep(50 * time.Millisecond)
		close(drain)
	}()
	_, err := planAndApply(exec)
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrInterrupted),
		"want ErrInterrupted, got %v", err)
	assert.Equal(t, int64(2), runs.Load(),
		"only the two in-flight Creates should complete after drain")
}

func TestApplyScheduleDrainBeforeDispatchSkipsEverything(t *testing.T) {
	var runs atomic.Int64
	libs := map[string]*Library{
		"slow": {
			Name: "slow",
			Resources: map[string]ResourceRegistration{
				"r": drainTrackerRegistration(&runs),
			},
		},
	}
	dag, syntaxSource := syntaxDAGAndBody(t,
		ubtest.ReadValidFixture(t, "testdata/ub/apply-drain", "before-dispatch"), libs)
	drain := make(chan struct{})
	close(drain)
	exec := &Executor{
		DAG:          dag,
		SyntaxSource: syntaxSource,
		Libraries:    libs,
		Store:        newStateStore(t),
		Factory:      state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"},
		Parallelism:  2,
		Drain:        drain,
	}
	_, err := planAndApply(exec)
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrInterrupted),
		"want ErrInterrupted, got %v", err)
	assert.Equal(t, int64(0), runs.Load(),
		"no Create should run when drain fires before dispatch")
}

type cancelIgnoringResource struct {
	Name    string
	runs    *atomic.Int64
	started chan struct{}
	release chan struct{}
}

func (r *cancelIgnoringResource) Create(
	_ context.Context, _ any,
) (*slowResourceOutput, error) {
	if r.runs.Add(1) == 1 {
		close(r.started)
		<-r.release
	}
	return &slowResourceOutput{Name: r.Name}, nil
}

func (r *cancelIgnoringResource) Read(
	_ context.Context, _ any, _ Prior[cancelIgnoringResource, *slowResourceOutput, any],
) (*slowResourceOutput, error) {
	return nil, ErrNotFound
}

func (r *cancelIgnoringResource) Update(
	_ context.Context, _ any, _ Prior[cancelIgnoringResource, *slowResourceOutput, any],
) (*slowResourceOutput, error) {
	return &slowResourceOutput{Name: r.Name}, nil
}

func (r *cancelIgnoringResource) Delete(
	_ context.Context, _ any, _ Prior[cancelIgnoringResource, *slowResourceOutput, any],
) error {
	return nil
}

func planToFile(t *testing.T, exec *Executor) *PlanFile {
	t.Helper()
	plan, err := exec.Plan(context.Background())
	require.NoError(t, err)
	encoded, err := EncodePlan(plan)
	require.NoError(t, err)
	pf, err := DecodePlan(encoded)
	require.NoError(t, err)
	return pf
}

func TestApplyScheduleCanceledContextStopsDispatch(t *testing.T) {
	tests := []struct {
		name      string
		cancelErr error
		wantErr   error
	}{
		{name: "plain cancel", cancelErr: nil, wantErr: context.Canceled},
		{name: "interrupted cause", cancelErr: ErrInterrupted, wantErr: ErrInterrupted},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var runs atomic.Int64
			started := make(chan struct{})
			release := make(chan struct{})
			libs := map[string]*Library{
				"slow": {
					Name: "slow",
					Resources: map[string]ResourceRegistration{
						"r": MakeResourceWith[cancelIgnoringResource, *slowResourceOutput, any](
							testResourceDefinition[
								cancelIgnoringResource, *slowResourceOutput, any,
							](),
							func() *cancelIgnoringResource {
								return &cancelIgnoringResource{
									runs:    &runs,
									started: started,
									release: release,
								}
							},
						),
					},
				},
			}
			dag, syntaxSource := syntaxDAGAndBody(
				t,
				ubtest.ReadValidFixture(t, "testdata/ub/apply-drain", "chained"),
				libs,
			)
			exec := &Executor{
				DAG:          dag,
				SyntaxSource: syntaxSource,
				Libraries:    libs,
				Store:        newStateStore(t),
				Factory: state.FactoryInfo{
					Name: "test-stack", Version: "v0", ContentRevision: "c0",
				},
				Parallelism: 2,
			}
			pf := planToFile(t, exec)

			ctx, cancel := context.WithCancelCause(context.Background())
			done := make(chan error, 1)
			go func() {
				_, applyErr := exec.ApplyPlan(ctx, pf)
				done <- applyErr
			}()
			<-started
			cancel(tt.cancelErr)
			close(release)

			err := <-done
			require.Error(t, err)
			assert.ErrorIs(t, err, tt.wantErr)
			assert.Equal(t, int64(1), runs.Load())
		})
	}
}

func TestApplyScheduleDrainDoesNotBusyLoop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var runs atomic.Int64
		started := make(chan struct{})
		release := make(chan struct{})
		libs := map[string]*Library{
			"slow": {
				Name: "slow",
				Resources: map[string]ResourceRegistration{
					"r": MakeResourceWith[cancelIgnoringResource, *slowResourceOutput, any](
						testResourceDefinition[
							cancelIgnoringResource, *slowResourceOutput, any,
						](),
						func() *cancelIgnoringResource {
							return &cancelIgnoringResource{
								runs:    &runs,
								started: started,
								release: release,
							}
						},
					),
				},
			},
		}
		dag, syntaxSource := syntaxDAGAndBody(
			t,
			ubtest.ReadValidFixture(t, "testdata/ub/apply-drain", "chained"),
			libs,
		)
		drain := make(chan struct{})
		exec := &Executor{
			DAG:          dag,
			SyntaxSource: syntaxSource,
			Libraries:    libs,
			Store:        newStateStore(t),
			Factory: state.FactoryInfo{
				Name: "test-stack", Version: "v0", ContentRevision: "c0",
			},
			Parallelism: 2,
			Drain:       drain,
		}
		pf := planToFile(t, exec)

		done := make(chan error, 1)
		go func() {
			_, applyErr := exec.ApplyPlan(context.Background(), pf)
			done <- applyErr
		}()
		<-started
		close(drain)
		synctest.Wait()
		close(release)

		err := <-done
		require.ErrorIs(t, err, ErrInterrupted)
		assert.Equal(t, int64(1), runs.Load())
	})
}
