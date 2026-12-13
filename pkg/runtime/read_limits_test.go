package runtime

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

type limitCheckRegistration struct {
	ResourceRegistration
	watched    map[string]bool
	active     atomic.Int32
	concurrent atomic.Bool
	unbounded  atomic.Int32
	overlap    chan struct{}
	waitOnRead time.Duration
	blockCtx   bool
}

func (r *limitCheckRegistration) Read(
	ctx context.Context, receiver, cfg any, prior resourcePrior,
) (any, error) {
	name, _ := prior.Inputs["name"].(string)
	if len(r.watched) > 0 && !r.watched[name] {
		return r.ResourceRegistration.Read(ctx, receiver, cfg, prior)
	}
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 2*time.Second {
		r.unbounded.Add(1)
	}
	if r.active.Add(1) > 1 {
		r.concurrent.Store(true)
		select {
		case <-r.overlap:
		default:
			close(r.overlap)
		}
	}
	defer r.active.Add(-1)
	if r.blockCtx {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	wait := r.waitOnRead
	if wait == 0 {
		wait = 80 * time.Millisecond
	}
	select {
	case <-r.overlap:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(wait):
	}
	return r.ResourceRegistration.Read(ctx, receiver, cfg, prior)
}

func TestReconciliationRespectsLockAndTimeout(t *testing.T) {
	tests := []struct {
		name    string
		fixture string
		watched map[string]bool
	}{
		{
			name:    "separate resources sharing lock",
			fixture: "shared-lock",
			watched: map[string]bool{"a": true, "b": true},
		},
		{
			name:    "for-each instances inherit lock and timeout",
			fixture: "foreach-lock",
			watched: map[string]bool{"one": true, "two": true},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var c resourceCounters
			libs := resourceModules(&c)
			res := &limitCheckRegistration{
				ResourceRegistration: libs["core"].Resources["thing"],
				watched:              tt.watched,
				overlap:              make(chan struct{}),
			}
			libs["core"].Resources["thing"] = res
			src := ubtest.ReadValidFixture(t, "testdata/ub/read-limits", tt.fixture)
			exec := planTestExecutor(
				t, src, libs, newStateStore(t), state.FactoryInfo{Name: "stack"},
			)
			exec.Parallelism = 2

			applyOnce(t, exec)
			require.EqualValues(t, 2, c.reads)
			assert.False(t, res.concurrent.Load())
			assert.Zero(t, res.unbounded.Load())

			// Plan pending reads, refresh, and destroy reads enforce the same limits.
			res.concurrent.Store(false)
			res.unbounded.Store(0)
			_, err := exec.Plan(t.Context())
			require.NoError(t, err)
			assert.False(t, res.concurrent.Load())
			assert.Zero(t, res.unbounded.Load())

			res.concurrent.Store(false)
			res.unbounded.Store(0)
			_, err = exec.Refresh(t.Context())
			require.NoError(t, err)
			assert.False(t, res.concurrent.Load())
			assert.Zero(t, res.unbounded.Load())

			res.concurrent.Store(false)
			res.unbounded.Store(0)
			exec.Destroy = true
			_, err = exec.Plan(t.Context())
			require.NoError(t, err)
			assert.False(t, res.concurrent.Load())
			assert.Zero(t, res.unbounded.Load())
		})
	}
}

func TestReconciliationHonorsTimeoutBestEffort(t *testing.T) {
	var c resourceCounters
	libs := resourceModules(&c)
	res := &limitCheckRegistration{
		ResourceRegistration: libs["core"].Resources["thing"],
		overlap:              make(chan struct{}),
		blockCtx:             true,
	}
	libs["core"].Resources["thing"] = res
	src := ubtest.ReadValidFixture(t, "testdata/ub/read-limits", "short-timeout")
	exec := planTestExecutor(t, src, libs, newStateStore(t), state.FactoryInfo{Name: "stack"})

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	plan, err := exec.Plan(ctx)
	require.NoError(t, err)
	body, err := EncodePlan(plan)
	require.NoError(t, err)
	saved, err := DecodePlan(body)
	require.NoError(t, err)
	start := time.Now()
	_, err = exec.ApplyPlan(ctx, saved)
	require.NoError(t, err)
	assert.Less(t, time.Since(start), time.Second)
	assert.Zero(t, res.unbounded.Load())
}

func TestRunBoundedReadsIndependentLocksAndCancellation(t *testing.T) {
	t.Run("independent locks run concurrently without starving worker slots", func(t *testing.T) {
		aStarted := make(chan struct{})
		cStarted := make(chan struct{})
		release := make(chan struct{})
		var bStarted atomic.Bool
		var bDeadlineAfterWait atomic.Bool
		var aDoneAt atomic.Int64

		jobs := []boundedReadJob[string]{
			{item: "a", lock: "x", timeout: time.Second},
			{item: "b", lock: "x", timeout: 200 * time.Millisecond},
			{item: "c", lock: "y", timeout: time.Second},
		}
		go func() {
			<-aStarted
			<-cStarted
			time.Sleep(60 * time.Millisecond)
			close(release)
		}()

		runBoundedReads(t.Context(), 2, jobs, func(ctx context.Context, _ int, item string) {
			switch item {
			case "a":
				close(aStarted)
				<-release
				aDoneAt.Store(time.Now().UnixNano())
			case "b":
				bStarted.Store(true)
				if dl, ok := ctx.Deadline(); ok && time.Until(dl) > 100*time.Millisecond {
					bDeadlineAfterWait.Store(true)
				}
			case "c":
				close(cStarted)
				<-release
			}
		}, nil)

		assert.True(t, bStarted.Load())
		assert.True(t, bDeadlineAfterWait.Load())
		assert.NotZero(t, aDoneAt.Load())
	})

	t.Run("cancellation skips queued jobs", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		jobs := []boundedReadJob[int]{
			{item: 0, lock: "x"},
			{item: 1, lock: "x"},
		}
		var started atomic.Int32
		var canceled atomic.Int32
		runBoundedReads(ctx, 2, jobs, func(_ context.Context, _ int, _ int) {
			started.Add(1)
			cancel()
			time.Sleep(30 * time.Millisecond)
		}, func(_ int, _ int, err error) {
			if err != nil {
				canceled.Add(1)
			}
		})
		assert.EqualValues(t, 1, started.Load())
		assert.EqualValues(t, 1, canceled.Load())
	})
}
