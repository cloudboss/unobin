package runtime

import (
	"context"
	"time"
)

type PlanOp string

const (
	PlanOpLoadState PlanOp = "load-state"
	PlanOpRefresh   PlanOp = "refresh"
	PlanOpRead      PlanOp = "read"
)

type PlanEvent struct {
	Address string
	Kind    Category
	Op      PlanOp
	Stage   ApplyStage
	Time    time.Time
	Elapsed time.Duration
	Err     error
}

func (e *Executor) emitPlanEvent(ev PlanEvent) {
	if e.PlanEvents == nil {
		return
	}
	if ev.Time.IsZero() {
		ev.Time = time.Now()
	}
	e.PlanEvents <- ev
}

func (e *Executor) initObservedRun(ctx context.Context) (*runState, error) {
	start := time.Now()
	e.emitPlanEvent(PlanEvent{
		Op:    PlanOpLoadState,
		Stage: StageStart,
		Time:  start,
	})
	revision, err := checkedCurrentRevision(ctx, e.Store)
	if err != nil {
		e.emitPlanEvent(PlanEvent{
			Op:      PlanOpLoadState,
			Stage:   StageFail,
			Elapsed: time.Since(start),
			Err:     err,
		})
		return nil, err
	}
	rs, err := e.initRun(ctx, revision, e.Inputs)
	if err != nil {
		e.emitPlanEvent(PlanEvent{
			Op:      PlanOpLoadState,
			Stage:   StageFail,
			Elapsed: time.Since(start),
			Err:     err,
		})
		return nil, err
	}
	e.emitPlanEvent(PlanEvent{
		Op:      PlanOpLoadState,
		Stage:   StageDone,
		Elapsed: time.Since(start),
	})
	rs.operation.onPlanEvent = e.emitPlanEvent
	return rs, nil
}
