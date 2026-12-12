package runtime

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

func (op *operationContext) acquire(
	waitCtx context.Context,
	key acquisitionKey,
	run func(context.Context) (*evaluatedValue, error),
) (*evaluatedValue, error) {
	slot, err := op.startAcquisition(waitCtx, key, run)
	if err != nil {
		return nil, err
	}
	return slot.wait(waitCtx)
}

func TestAcquisitionSlotSharesSingleReadAcrossConcurrentConsumers(t *testing.T) {
	op := newOperationContext(context.Background())
	defer op.finish()

	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int64
	key := acquisitionKey{address: "data-source.session", binding: "example.lookup", generation: 0}

	run := func(context.Context) (*evaluatedValue, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		<-release
		return newEvaluatedValue(map[string]any{"token": "shared-secret"})
	}

	var wg sync.WaitGroup
	results := make([]*evaluatedValue, 4)
	errs := make([]error, 4)
	for i := range results {
		wg.Go(func() {
			results[i], errs[i] = op.acquire(context.Background(), key, run)
		})
	}
	<-started
	close(release)
	wg.Wait()

	require.Equal(t, int64(1), calls.Load())
	for i := range results {
		require.NoError(t, errs[i])
		require.Same(t, results[0], results[i])
	}
}

func TestAcquisitionSlotSharesFailureAndPanicAndAllowsFreshOperationRetry(t *testing.T) {
	t.Run("shared failure retries in fresh operation", func(t *testing.T) {
		key := acquisitionKey{address: "data-source.session", binding: "example.lookup"}
		wantErr := errors.New("lookup unavailable")
		var calls atomic.Int64

		first := newOperationContext(context.Background())
		defer first.finish()
		started := make(chan struct{})
		release := make(chan struct{})
		var wg sync.WaitGroup
		errs := make([]error, 2)
		failRun := func(context.Context) (*evaluatedValue, error) {
			if calls.Add(1) == 1 {
				close(started)
			}
			<-release
			return nil, wantErr
		}
		for i := range errs {
			wg.Go(func() {
				_, errs[i] = first.acquire(context.Background(), key, failRun)
			})
		}
		<-started
		close(release)
		wg.Wait()
		require.Equal(t, int64(1), calls.Load())
		require.ErrorIs(t, errs[0], wantErr)
		require.ErrorIs(t, errs[1], wantErr)

		second := newOperationContext(context.Background())
		defer second.finish()
		val, err := second.acquire(
			context.Background(),
			key,
			func(context.Context) (*evaluatedValue, error) {
				calls.Add(1)
				return newEvaluatedValue(map[string]any{"token": "recovered"})
			},
		)
		require.NoError(t, err)
		require.Equal(t, int64(2), calls.Load())
		got, err := val.ordinaryMap()
		require.NoError(t, err)
		require.Equal(t, map[string]any{"token": "recovered"}, got)
	})

	t.Run("panic in acquisition does not deadlock waiters", func(t *testing.T) {
		op := newOperationContext(context.Background())
		defer op.finish()
		key := acquisitionKey{address: "data-source.panic", binding: "example.lookup"}
		started := make(chan struct{})
		release := make(chan struct{})
		var wg sync.WaitGroup
		errs := make([]error, 3)
		panicRun := func(context.Context) (*evaluatedValue, error) {
			close(started)
			<-release
			panic("boom")
		}
		for i := range errs {
			wg.Go(func() {
				_, errs[i] = op.acquire(context.Background(), key, panicRun)
			})
		}
		<-started
		close(release)
		wg.Wait()
		for _, err := range errs {
			require.ErrorContains(t, err, "boom")
		}
	})
}

func TestAcquisitionSlotWaiterCancellationAndOperationFinish(t *testing.T) {
	t.Run("first waiter cancel does not abort second consumer", func(t *testing.T) {
		op := newOperationContext(context.Background())
		key := acquisitionKey{address: "data-source.session", binding: "example.lookup"}
		started := make(chan struct{})
		release := make(chan struct{})
		workerDone := make(chan struct{})

		firstCtx, cancelFirst := context.WithCancel(context.Background())
		firstErrCh := make(chan error, 1)
		go func() {
			_, err := op.acquire(firstCtx, key, func(ctx context.Context) (*evaluatedValue, error) {
				defer close(workerDone)
				close(started)
				select {
				case <-release:
					return newEvaluatedValue(map[string]any{"token": "ok"})
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			})
			firstErrCh <- err
		}()

		<-started
		secondDone := make(chan *evaluatedValue, 1)
		secondErrCh := make(chan error, 1)
		go func() {
			val, err := op.acquire(
				context.Background(),
				key,
				func(context.Context) (*evaluatedValue, error) {
					t.Error("second consumer must not run a duplicate acquisition")
					return nil, nil
				},
			)
			secondDone <- val
			secondErrCh <- err
		}()

		cancelFirst()
		require.ErrorIs(t, <-firstErrCh, context.Canceled)

		close(release)
		require.NoError(t, <-secondErrCh)
		got, err := (<-secondDone).ordinaryMap()
		require.NoError(t, err)
		require.Equal(t, map[string]any{"token": "ok"}, got)
		<-workerDone
		op.finish()
	})

	t.Run("operation finish cancels and waits for active worker", func(t *testing.T) {
		op := newOperationContext(context.Background())
		key := acquisitionKey{address: "data-source.slow", binding: "example.lookup"}
		started := make(chan struct{})
		var workerExited atomic.Bool

		errCh := make(chan error, 1)
		go func() {
			_, err := op.acquire(
				context.Background(),
				key,
				func(ctx context.Context) (*evaluatedValue, error) {
					close(started)
					<-ctx.Done()
					workerExited.Store(true)
					return nil, ctx.Err()
				},
			)
			errCh <- err
		}()

		<-started
		op.finish()
		require.True(t, workerExited.Load())
		require.ErrorIs(t, <-errCh, context.Canceled)
	})
}

func TestScopedConfigCacheAndGenerationsIsolatePriorAndDesired(t *testing.T) {
	op := newOperationContext(context.Background())
	defer op.finish()

	priorKey := configCacheKey{address: "library-config.api", view: "prior", generation: 0}
	desiredKey := configCacheKey{address: "library-config.api", view: "desired", generation: 1}
	op.storeScopedConfiguration(priorKey, "prior-cfg")
	op.storeScopedConfiguration(desiredKey, "desired-cfg")

	gotPrior, ok := op.scopedConfiguration(priorKey)
	require.True(t, ok)
	require.Equal(t, "prior-cfg", gotPrior)
	gotDesired, ok := op.scopedConfiguration(desiredKey)
	require.True(t, ok)
	require.Equal(t, "desired-cfg", gotDesired)

	unchanged := lookupGeneration(map[string]bool{"resource.other": true}, []string{"resource.base"})
	require.Equal(t, uint64(0), unchanged)
	mutated := lookupGeneration(map[string]bool{"resource.base": true}, []string{"resource.base"})
	require.Equal(t, uint64(1), mutated)
}
