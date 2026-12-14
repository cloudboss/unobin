package runtime

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/sdk/state"
)

func collectPlanEvents(events <-chan PlanEvent) []PlanEvent {
	var out []PlanEvent
	for ev := range events {
		out = append(out, ev)
	}
	return out
}

func TestPlanEventsEmitsStateDataAndResourceRefresh(t *testing.T) {
	src := planDataFixture(t, "data-consumer")
	val := "hello"
	var reads int64
	libs := dataPlanModules(&val, &reads)
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}

	exec := planTestExecutor(t, src, libs, store, stack)
	applyOnce(t, exec)

	events := make(chan PlanEvent, 32)
	exec = planTestExecutor(t, src, libs, store, stack)
	exec.PlanEvents = events
	_, err := exec.Plan(t.Context())
	close(events)
	require.NoError(t, err)

	collected := collectPlanEvents(events)
	type key struct {
		op    PlanOp
		addr  string
		kind  Category
		stage ApplyStage
	}
	seen := make([]key, 0, len(collected))
	for _, ev := range collected {
		seen = append(seen, key{op: ev.Op, addr: ev.Address, kind: ev.Kind, stage: ev.Stage})
		assert.False(t, ev.Time.IsZero())
		assert.Nil(t, ev.Err)
	}
	assert.Contains(t, seen, key{op: PlanOpLoadState, stage: StageStart})
	assert.Contains(t, seen, key{op: PlanOpLoadState, stage: StageDone})
	assert.Contains(t, seen, key{
		op: PlanOpRead, addr: "data-source.cfg", kind: NodeDataSource, stage: StageStart,
	})
	assert.Contains(t, seen, key{
		op: PlanOpRead, addr: "data-source.cfg", kind: NodeDataSource, stage: StageDone,
	})
	assert.Contains(t, seen, key{
		op: PlanOpRefresh, addr: "resource.one", kind: NodeResource, stage: StageStart,
	})
	assert.Contains(t, seen, key{
		op: PlanOpRefresh, addr: "resource.one", kind: NodeResource, stage: StageDone,
	})
}

func TestPlanEventsTreatsNotFoundResourceReadAsDone(t *testing.T) {
	src := refreshFixture(t, "resource-one")
	var c resourceCounters
	libs := resourceModules(&c)
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}
	applyOnce(t, refreshTestExecutor(t, src, libs, store, stack))

	c.readFn = func(any) (any, error) {
		return nil, ErrNotFound
	}
	events := make(chan PlanEvent, 16)
	exec := refreshTestExecutor(t, src, libs, store, stack)
	exec.PlanEvents = events
	_, err := exec.Plan(t.Context())
	close(events)
	require.NoError(t, err)

	var sawDone, sawFail bool
	for _, ev := range collectPlanEvents(events) {
		if ev.Op == PlanOpRefresh && ev.Address == "resource.one" {
			if ev.Stage == StageDone {
				sawDone = true
				assert.Nil(t, ev.Err)
			}
			if ev.Stage == StageFail {
				sawFail = true
			}
		}
	}
	assert.True(t, sawDone)
	assert.False(t, sawFail)
}

func TestPlanEventsEmitsFailOnReadError(t *testing.T) {
	src := refreshFixture(t, "resource-one")
	var c resourceCounters
	libs := resourceModules(&c)
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}
	applyOnce(t, refreshTestExecutor(t, src, libs, store, stack))

	c.readFn = func(any) (any, error) {
		return nil, errors.New("provider timeout")
	}
	events := make(chan PlanEvent, 16)
	exec := refreshTestExecutor(t, src, libs, store, stack)
	exec.PlanEvents = events
	_, err := exec.Plan(t.Context())
	close(events)
	require.Error(t, err)

	var sawFail bool
	for _, ev := range collectPlanEvents(events) {
		if ev.Op == PlanOpRefresh && ev.Address == "resource.one" && ev.Stage == StageFail {
			sawFail = true
			require.ErrorContains(t, ev.Err, "provider timeout")
		}
	}
	assert.True(t, sawFail)
}

func TestPlanEventsCoversDestroyAndRefresh(t *testing.T) {
	src := refreshFixture(t, "resource-one")
	var c resourceCounters
	libs := resourceModules(&c)
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}
	applyOnce(t, refreshTestExecutor(t, src, libs, store, stack))

	destroyEvents := make(chan PlanEvent, 16)
	destroyExec := refreshTestExecutor(t, src, libs, store, stack)
	destroyExec.Destroy = true
	destroyExec.PlanEvents = destroyEvents
	_, err := destroyExec.Plan(t.Context())
	close(destroyEvents)
	require.NoError(t, err)

	var sawDestroyRefresh bool
	for _, ev := range collectPlanEvents(destroyEvents) {
		if ev.Op == PlanOpRefresh && ev.Address == "resource.one" && ev.Stage == StageDone {
			sawDestroyRefresh = true
		}
	}
	assert.True(t, sawDestroyRefresh)

	refreshEvents := make(chan PlanEvent, 16)
	refreshExec := refreshTestExecutor(t, src, libs, store, stack)
	refreshExec.PlanEvents = refreshEvents
	_, err = refreshExec.Refresh(context.Background())
	close(refreshEvents)
	require.NoError(t, err)

	var sawStateDone, sawRefreshDone bool
	for _, ev := range collectPlanEvents(refreshEvents) {
		if ev.Op == PlanOpLoadState && ev.Stage == StageDone {
			sawStateDone = true
		}
		if ev.Op == PlanOpRefresh && ev.Address == "resource.one" && ev.Stage == StageDone {
			sawRefreshDone = true
		}
	}
	assert.True(t, sawStateDone)
	assert.True(t, sawRefreshDone)
}

func TestApplyPlanDoesNotEmitPlanEvents(t *testing.T) {
	src := planDataFixture(t, "data-consumer")
	val := "hello"
	var reads int64
	libs := dataPlanModules(&val, &reads)
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}

	exec := planTestExecutor(t, src, libs, store, stack)
	plan, err := exec.Plan(t.Context())
	require.NoError(t, err)

	planEvents := make(chan PlanEvent, 16)
	exec.PlanEvents = planEvents
	_, err = planAndApplyExisting(exec, plan)
	close(planEvents)
	require.NoError(t, err)
	assert.Empty(t, collectPlanEvents(planEvents))
}
