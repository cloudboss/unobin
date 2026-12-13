package runtime

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

type stateContextObservation struct {
	op          string
	hadDeadline bool
	ctxErr      error
}

type blockingStateBackend struct {
	state.Backend

	mu           sync.Mutex
	blockOp      string
	blockUnlock  bool
	started      chan struct{}
	startOnce    sync.Once
	observations []stateContextObservation
	unlockCalls  int
}

func newBlockingStateBackend(base state.Backend, blockOp string) *blockingStateBackend {
	return &blockingStateBackend{
		Backend: base,
		blockOp: blockOp,
		started: make(chan struct{}),
	}
}

func (b *blockingStateBackend) observe(op string, ctx context.Context) {
	_, ok := ctx.Deadline()
	b.mu.Lock()
	b.observations = append(b.observations, stateContextObservation{
		op:          op,
		hadDeadline: ok,
		ctxErr:      ctx.Err(),
	})
	b.mu.Unlock()
}

func (b *blockingStateBackend) maybeBlock(op string, ctx context.Context) error {
	if b.blockOp != op {
		return nil
	}
	b.startOnce.Do(func() { close(b.started) })
	<-ctx.Done()
	return ctx.Err()
}

func (b *blockingStateBackend) CurrentRev(ctx context.Context) (string, error) {
	b.observe("current-rev", ctx)
	if err := b.maybeBlock("current-rev", ctx); err != nil {
		return "", err
	}
	return b.Backend.CurrentRev(ctx)
}

func (b *blockingStateBackend) Get(ctx context.Context, rev string) (*state.Snapshot, error) {
	b.observe("get", ctx)
	if err := b.maybeBlock("get", ctx); err != nil {
		return nil, err
	}
	return b.Backend.Get(ctx, rev)
}

func (b *blockingStateBackend) Write(ctx context.Context, snap *state.Snapshot) (string, error) {
	b.observe("write", ctx)
	if err := b.maybeBlock("write", ctx); err != nil {
		return "", err
	}
	return b.Backend.Write(ctx, snap)
}

func (b *blockingStateBackend) SetCurrent(ctx context.Context, rev string) error {
	b.observe("set-current", ctx)
	if err := b.maybeBlock("set-current", ctx); err != nil {
		return err
	}
	return b.Backend.SetCurrent(ctx, rev)
}

func (b *blockingStateBackend) Lock(ctx context.Context) (state.Lock, error) {
	lock, err := b.Backend.Lock(ctx)
	if err != nil {
		return nil, err
	}
	return &blockingStateLock{Lock: lock, backend: b}, nil
}

type blockingStateLock struct {
	state.Lock
	backend *blockingStateBackend
}

func (l *blockingStateLock) Unlock(ctx context.Context) error {
	l.backend.observe("unlock", ctx)
	l.backend.mu.Lock()
	l.backend.unlockCalls++
	block := l.backend.blockUnlock
	l.backend.mu.Unlock()
	if block {
		l.backend.startOnce.Do(func() { close(l.backend.started) })
		<-ctx.Done()
		_ = l.Lock.Unlock(context.Background())
		return ctx.Err()
	}
	return l.Lock.Unlock(ctx)
}

type cancelAfterCreateResource struct {
	Name   string
	Size   int64
	cancel context.CancelFunc
}

type cancelAfterCreateOutput struct {
	ID string
}

type cancelAfterCreatePrior = Prior[
	cancelAfterCreateResource, *cancelAfterCreateOutput, NoConfig,
]

func (r *cancelAfterCreateResource) Create(
	_ context.Context, _ NoConfig,
) (*cancelAfterCreateOutput, error) {
	if r.cancel != nil {
		r.cancel()
	}
	return &cancelAfterCreateOutput{ID: "created-" + r.Name}, nil
}

func (r *cancelAfterCreateResource) Read(
	_ context.Context, _ NoConfig, prior cancelAfterCreatePrior,
) (*cancelAfterCreateOutput, error) {
	return prior.Outputs, nil
}

func (r *cancelAfterCreateResource) Update(
	_ context.Context, _ NoConfig, _ cancelAfterCreatePrior,
) (*cancelAfterCreateOutput, error) {
	return &cancelAfterCreateOutput{ID: "updated-" + r.Name}, nil
}

func (r *cancelAfterCreateResource) Delete(
	_ context.Context, _ NoConfig, _ cancelAfterCreatePrior,
) error {
	return nil
}

func cancelTestLibraries(cancel context.CancelFunc) map[string]*Library {
	return map[string]*Library{
		"core": {
			Name:        "core",
			LibraryPath: "example.com/core",
			Resources: map[string]ResourceRegistration{
				"thing": MakeResourceWith[cancelAfterCreateResource, *cancelAfterCreateOutput, NoConfig](
					ResourceDefinition[cancelAfterCreateResource, *cancelAfterCreateOutput, NoConfig]{
						SchemaVersion: 1,
					},
					func() *cancelAfterCreateResource {
						return &cancelAfterCreateResource{cancel: cancel}
					},
				),
			},
		},
	}
}

func TestPlanAndRefreshCancelBlockedStateReads(t *testing.T) {
	src := ubtest.ReadValidFixture(t, "testdata/ub/apply-plan", "apply-plan-creates-resource")
	info := state.FactoryInfo{Name: "test", Version: "v0", ContentRevision: "c0"}

	for _, op := range []string{"current-rev", "get"} {
		t.Run("plan/"+op, func(t *testing.T) {
			base := newStateStore(t)
			if op == "get" {
				seedIncrementalState(t, base)
			}
			store := newBlockingStateBackend(base, op)
			exec := executorTestExecutor(t, src, cancelTestLibraries(nil), store, info)

			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() {
				_, err := exec.Plan(ctx)
				done <- err
			}()
			select {
			case <-store.started:
			case <-time.After(5 * time.Second):
				t.Fatal("state read did not start")
			}
			cancel()
			select {
			case err := <-done:
				require.ErrorIs(t, err, context.Canceled)
			case <-time.After(2 * time.Second):
				t.Fatal("Plan did not stop after cancellation")
			}
		})

		t.Run("refresh/"+op, func(t *testing.T) {
			base := newStateStore(t)
			if op == "get" {
				seedIncrementalState(t, base)
			}
			store := newBlockingStateBackend(base, op)
			exec := executorTestExecutor(t, src, cancelTestLibraries(nil), store, info)

			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() {
				_, err := exec.Refresh(ctx)
				done <- err
			}()
			select {
			case <-store.started:
			case <-time.After(5 * time.Second):
				t.Fatal("state read did not start")
			}
			cancel()
			select {
			case err := <-done:
				require.ErrorIs(t, err, context.Canceled)
			case <-time.After(2 * time.Second):
				t.Fatal("Refresh did not stop after cancellation")
			}

			// Unlock must still succeed with its own live bounded context.
			store.mu.Lock()
			unlockCalls := store.unlockCalls
			observations := append([]stateContextObservation(nil), store.observations...)
			store.mu.Unlock()
			require.Equal(t, 1, unlockCalls)
			var sawUnlock bool
			for _, obs := range observations {
				if obs.op == "unlock" {
					sawUnlock = true
					assert.True(t, obs.hadDeadline)
					assert.NoError(t, obs.ctxErr)
				}
			}
			require.True(t, sawUnlock)
		})
	}
}

func TestApplyPersistsAndUnlocksAfterCancelOnCompletedProviderCall(t *testing.T) {
	src := ubtest.ReadValidFixture(t, "testdata/ub/apply-plan", "apply-plan-creates-resource")
	info := state.FactoryInfo{Name: "test", Version: "v0", ContentRevision: "c0"}
	base := newStateStore(t)
	store := newBlockingStateBackend(base, "")

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	exec := executorTestExecutor(t, src, cancelTestLibraries(cancel), store, info)

	plan, err := exec.Plan(t.Context())
	require.NoError(t, err)
	raw, err := EncodePlan(plan)
	require.NoError(t, err)
	pf, err := DecodePlan(raw)
	require.NoError(t, err)

	_, err = exec.ApplyPlan(ctx, pf)
	require.ErrorIs(t, err, context.Canceled)

	// Completed create must be saved and the stack lock released.
	saved, err := base.Current(t.Context())
	require.NoError(t, err)
	require.NotNil(t, saved.Find("resource.one"))
	lock, err := base.Lock(t.Context())
	require.NoError(t, err)
	require.NoError(t, lock.Unlock(t.Context()))

	store.mu.Lock()
	observations := append([]stateContextObservation(nil), store.observations...)
	store.mu.Unlock()
	seen := map[string]bool{}
	for _, obs := range observations {
		if obs.op == "write" || obs.op == "set-current" || obs.op == "unlock" {
			seen[obs.op] = true
			assert.True(t, obs.hadDeadline, "%s should have a finite deadline", obs.op)
			assert.NoError(t, obs.ctxErr, "%s should not inherit caller cancellation", obs.op)
		}
	}
	assert.True(t, seen["write"])
	assert.True(t, seen["set-current"])
	assert.True(t, seen["unlock"])
}

func TestApplyStopsStalledPersistAtPersistDeadline(t *testing.T) {
	src := ubtest.ReadValidFixture(t, "testdata/ub/apply-plan", "apply-plan-creates-resource")
	info := state.FactoryInfo{Name: "test", Version: "v0", ContentRevision: "c0"}

	for _, op := range []string{"write", "set-current"} {
		t.Run(op, func(t *testing.T) {
			base := newStateStore(t)
			store := newBlockingStateBackend(base, op)
			exec := executorTestExecutor(t, src, cancelTestLibraries(nil), store, info)
			exec.persistTimeout = 50 * time.Millisecond

			plan, err := exec.Plan(t.Context())
			require.NoError(t, err)
			raw, err := EncodePlan(plan)
			require.NoError(t, err)
			pf, err := DecodePlan(raw)
			require.NoError(t, err)

			done := make(chan error, 1)
			go func() {
				_, err := exec.ApplyPlan(t.Context(), pf)
				done <- err
			}()
			select {
			case err := <-done:
				require.ErrorIs(t, err, context.DeadlineExceeded)
				require.ErrorContains(t, err, "create completed but state write failed")
			case <-time.After(2 * time.Second):
				t.Fatal("ApplyPlan did not stop at persistTimeout")
			}

			// Lock is still released after persist times out.
			lock, err := base.Lock(t.Context())
			require.NoError(t, err)
			require.NoError(t, lock.Unlock(t.Context()))
		})
	}
}

func TestApplyAndRefreshStopStalledUnlockAtUnlockDeadline(t *testing.T) {
	src := ubtest.ReadValidFixture(t, "testdata/ub/apply-plan", "apply-plan-creates-resource")
	info := state.FactoryInfo{Name: "test", Version: "v0", ContentRevision: "c0"}

	t.Run("apply", func(t *testing.T) {
		base := newStateStore(t)
		store := newBlockingStateBackend(base, "")
		store.blockUnlock = true
		exec := executorTestExecutor(t, src, cancelTestLibraries(nil), store, info)
		exec.unlockTimeout = 50 * time.Millisecond

		plan, err := exec.Plan(t.Context())
		require.NoError(t, err)
		raw, err := EncodePlan(plan)
		require.NoError(t, err)
		pf, err := DecodePlan(raw)
		require.NoError(t, err)

		done := make(chan error, 1)
		go func() {
			_, err := exec.ApplyPlan(t.Context(), pf)
			done <- err
		}()
		select {
		case err := <-done:
			var unlockErr *StateUnlockError
			require.True(t, errors.As(err, &unlockErr))
			require.ErrorIs(t, err, context.DeadlineExceeded)
		case <-time.After(2 * time.Second):
			t.Fatal("ApplyPlan did not stop at unlockTimeout")
		}
	})

	t.Run("refresh", func(t *testing.T) {
		base := newStateStore(t)
		store := newBlockingStateBackend(base, "")
		store.blockUnlock = true
		exec := executorTestExecutor(t, src, cancelTestLibraries(nil), store, info)
		exec.unlockTimeout = 50 * time.Millisecond

		done := make(chan error, 1)
		go func() {
			_, err := exec.Refresh(t.Context())
			done <- err
		}()
		select {
		case err := <-done:
			var unlockErr *StateUnlockError
			require.True(t, errors.As(err, &unlockErr))
			require.ErrorIs(t, err, context.DeadlineExceeded)
		case <-time.After(2 * time.Second):
			t.Fatal("Refresh did not stop at unlockTimeout")
		}
	})
}
