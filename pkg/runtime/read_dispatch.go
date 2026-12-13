package runtime

import (
	"context"
	"sync"
	"time"
)

type boundedReadJob[T any] struct {
	item    T
	lock    string
	timeout time.Duration
}

func (e *Executor) nodeLimits(addr string) (string, time.Duration) {
	if e.DAG == nil {
		return "", 0
	}
	node := e.DAG.Nodes[declarationAddress(addr)]
	if node == nil {
		return "", 0
	}
	return node.LockName, node.Timeout
}

func runBoundedReads[T any](
	ctx context.Context,
	parallelism int,
	jobs []boundedReadJob[T],
	run func(ctx context.Context, idx int, item T),
	onCancel func(idx int, item T, err error),
) {
	if len(jobs) == 0 {
		return
	}
	if parallelism < 1 {
		parallelism = 1
	}

	ready := make([]int, len(jobs))
	for i := range jobs {
		ready[i] = i
	}
	heldLocks := map[string]bool{}
	waitingByLock := map[string][]int{}
	doneCh := make(chan int, parallelism)
	inFlight := 0
	var wg sync.WaitGroup

	cancelRemaining := func(err error) {
		for _, idx := range ready {
			if onCancel != nil {
				onCancel(idx, jobs[idx].item, err)
			}
		}
		ready = nil
		for lock, q := range waitingByLock {
			for _, idx := range q {
				if onCancel != nil {
					onCancel(idx, jobs[idx].item, err)
				}
			}
			delete(waitingByLock, lock)
		}
	}

	for inFlight > 0 || len(ready) > 0 || len(waitingByLock) > 0 {
		if err := ctx.Err(); err != nil {
			cancelRemaining(err)
			if inFlight == 0 {
				break
			}
			idx := <-doneCh
			inFlight--
			if lock := jobs[idx].lock; lock != "" {
				delete(heldLocks, lock)
			}
			continue
		}
		for inFlight < parallelism && len(ready) > 0 {
			idx := ready[0]
			ready = ready[1:]
			lock := jobs[idx].lock
			if lock != "" && heldLocks[lock] {
				waitingByLock[lock] = append(waitingByLock[lock], idx)
				continue
			}
			if lock != "" {
				heldLocks[lock] = true
			}
			inFlight++
			job := jobs[idx]
			wg.Go(func() {
				defer func() { doneCh <- idx }()
				callCtx := ctx
				cancel := func() {}
				if job.timeout > 0 {
					callCtx, cancel = context.WithTimeout(ctx, job.timeout)
				}
				defer cancel()
				run(callCtx, idx, job.item)
			})
		}
		if inFlight == 0 {
			break
		}
		select {
		case idx := <-doneCh:
			inFlight--
			if lock := jobs[idx].lock; lock != "" {
				delete(heldLocks, lock)
				if q := waitingByLock[lock]; len(q) > 0 {
					ready = append(ready, q[0])
					if len(q) == 1 {
						delete(waitingByLock, lock)
					} else {
						waitingByLock[lock] = q[1:]
					}
				}
			}
		case <-ctx.Done():
			cancelRemaining(ctx.Err())
		}
	}
	wg.Wait()
}
