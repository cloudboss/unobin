package runtime

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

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

func TestOperationGraphOrderingCycleLockTimeoutAndDrain(t *testing.T) {
	t.Run("full composite and destroy preparation sequence", func(t *testing.T) {
		g := newOperationGraph()
		var mu sync.Mutex
		var order []string
		appendStep := func(label string) func(context.Context) error {
			return func(context.Context) error {
				mu.Lock()
				order = append(order, label)
				mu.Unlock()
				return nil
			}
		}
		scopeIn := operationNodeID{kind: opNodeScopeEntry, address: "resource.app", view: "prior"}
		readPrereq := operationNodeID{kind: opNodeCRUD, address: "resource.prereq", view: "prior"}
		acquire := operationNodeID{
			kind: opNodeAcquire, address: "data-source.session", view: "prior",
		}
		evalCfg := operationNodeID{
			kind: opNodeEvalConfig, address: "library-config.api", view: "prior",
		}
		delConsumer := operationNodeID{
			kind: opNodeCRUD, address: "resource.app/resource.consumer", view: "destroy",
		}
		delPrereq := operationNodeID{
			kind: opNodeCRUD, address: "resource.prereq", view: "destroy",
		}
		compDone := operationNodeID{
			kind: opNodeCompositeComplete, address: "resource.app", view: "destroy",
		}

		for _, n := range []*operationNode{
			{id: scopeIn, run: appendStep("scope-entry")},
			{id: readPrereq, run: appendStep("read-prereq")},
			{id: acquire, run: appendStep("acquire-session")},
			{id: evalCfg, run: appendStep("eval-config")},
			{id: delConsumer, run: appendStep("delete-consumer")},
			{id: delPrereq, run: appendStep("delete-prereq")},
			{id: compDone, run: appendStep("composite-complete")},
		} {
			require.NoError(t, g.addNode(n))
		}
		require.NoError(t, g.addEdge(scopeIn, readPrereq, edgeEvalPrereq))
		require.NoError(t, g.addEdge(readPrereq, acquire, edgeEvalPrereq))
		require.NoError(t, g.addEdge(acquire, evalCfg, edgeEvalPrereq))
		require.NoError(t, g.addEdge(evalCfg, delConsumer, edgeEvalPrereq))
		require.NoError(t, g.addEdge(delConsumer, delPrereq, edgeDestroyOrder))
		require.NoError(t, g.addEdge(delPrereq, compDone, edgeManagedDep))

		op := newOperationContext(context.Background())
		defer op.finish()
		require.NoError(t, runOperationGraph(context.Background(), op, g, operationRunOptions{
			parallelism: 4,
		}))
		require.Equal(t, []string{
			"scope-entry", "read-prereq", "acquire-session", "eval-config",
			"delete-consumer", "delete-prereq", "composite-complete",
		}, order)
	})

	t.Run("static cycle rejected before execution", func(t *testing.T) {
		g := newOperationGraph()
		a := operationNodeID{kind: opNodeCRUD, address: "resource.a"}
		b := operationNodeID{kind: opNodeCRUD, address: "resource.b"}
		var ran atomic.Bool
		require.NoError(t, g.addNode(&operationNode{id: a, run: func(context.Context) error {
			ran.Store(true)
			return nil
		}}))
		require.NoError(t, g.addNode(&operationNode{id: b, run: func(context.Context) error {
			ran.Store(true)
			return nil
		}}))
		require.NoError(t, g.addEdge(a, b, edgeManagedDep))
		require.NoError(t, g.addEdge(b, a, edgeManagedDep))

		op := newOperationContext(context.Background())
		defer op.finish()
		err := runOperationGraph(context.Background(), op, g, operationRunOptions{})
		require.ErrorContains(t, err, "cycle")
		require.False(t, ran.Load())
	})

	t.Run("named lock serializes concurrent nodes", func(t *testing.T) {
		g := newOperationGraph()
		var active atomic.Int32
		var overlap atomic.Bool
		firstStarted := make(chan struct{})
		releaseFirst := make(chan struct{})
		var once sync.Once

		for _, addr := range []string{"resource.a", "resource.b"} {
			id := operationNodeID{kind: opNodeCRUD, address: addr}
			require.NoError(t, g.addNode(&operationNode{
				id:   id,
				lock: "shared",
				run: func(context.Context) error {
					if active.Add(1) > 1 {
						overlap.Store(true)
					}
					once.Do(func() {
						close(firstStarted)
						<-releaseFirst
					})
					active.Add(-1)
					return nil
				},
			}))
		}
		op := newOperationContext(context.Background())
		defer op.finish()
		done := make(chan error, 1)
		go func() {
			done <- runOperationGraph(
				context.Background(), op, g, operationRunOptions{parallelism: 2},
			)
		}()
		<-firstStarted
		close(releaseFirst)
		require.NoError(t, <-done)
		require.False(t, overlap.Load())
	})

	t.Run("drain stops new dispatches while finishing in-flight node", func(t *testing.T) {
		g := newOperationGraph()
		a := operationNodeID{kind: opNodeCRUD, address: "resource.a"}
		b := operationNodeID{kind: opNodeCRUD, address: "resource.b"}
		startedA := make(chan struct{})
		releaseA := make(chan struct{})
		var ranB atomic.Bool
		require.NoError(t, g.addNode(&operationNode{id: a, run: func(context.Context) error {
			close(startedA)
			<-releaseA
			return nil
		}}))
		require.NoError(t, g.addNode(&operationNode{id: b, run: func(context.Context) error {
			ranB.Store(true)
			return nil
		}}))
		require.NoError(t, g.addEdge(a, b, edgeManagedDep))

		drain := make(chan struct{})
		op := newOperationContext(context.Background())
		defer op.finish()
		done := make(chan error, 1)
		go func() {
			done <- runOperationGraph(context.Background(), op, g, operationRunOptions{
				parallelism: 2,
				drain:       drain,
			})
		}()
		<-startedA
		close(drain)
		close(releaseA)
		require.ErrorIs(t, <-done, ErrInterrupted)
		require.False(t, ranB.Load())
	})

	t.Run("node timeout cancels node context", func(t *testing.T) {
		g := newOperationGraph()
		id := operationNodeID{kind: opNodeCRUD, address: "resource.slow"}
		require.NoError(t, g.addNode(&operationNode{
			id:      id,
			timeout: 5 * time.Millisecond,
			run: func(ctx context.Context) error {
				<-ctx.Done()
				return ctx.Err()
			},
		}))
		op := newOperationContext(context.Background())
		defer op.finish()
		err := runOperationGraph(context.Background(), op, g, operationRunOptions{parallelism: 1})
		require.ErrorIs(t, err, context.DeadlineExceeded)
	})

	t.Run("drain and cancel do not busy-loop while node is in flight", func(t *testing.T) {
		for _, mode := range []string{"drain", "cancel"} {
			t.Run(mode, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					g := newOperationGraph()
					a := operationNodeID{kind: opNodeCRUD, address: "resource.a"}
					started := make(chan struct{})
					release := make(chan struct{})
					require.NoError(t, g.addNode(&operationNode{
						id: a,
						run: func(context.Context) error {
							close(started)
							<-release
							return nil
						},
					}))
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()
					drain := make(chan struct{})
					op := newOperationContext(context.Background())
					defer op.finish()
					done := make(chan error, 1)
					go func() {
						done <- runOperationGraph(ctx, op, g, operationRunOptions{
							parallelism: 1,
							drain:       drain,
						})
					}()
					<-started
					if mode == "drain" {
						close(drain)
					} else {
						cancel()
					}
					synctest.Wait()
					close(release)
					err := <-done
					if mode == "drain" {
						require.ErrorIs(t, err, ErrInterrupted)
					} else {
						require.ErrorIs(t, err, context.Canceled)
					}
				})
			})
		}
	})
}
