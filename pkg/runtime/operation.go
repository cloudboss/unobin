package runtime

import (
	"context"
	"sync"
	"time"

	"github.com/cloudboss/unobin/pkg/diagnostic"
)

type configCacheKey struct {
	address    string
	view       string
	generation uint64
}

type acquisitionKey struct {
	address    string
	binding    string
	generation uint64
}

type acquisitionSlot struct {
	done  chan struct{}
	value *evaluatedValue
	err   error
}

type operationContext struct {
	ctx        context.Context
	cancel     context.CancelFunc
	done       chan struct{}
	once       sync.Once
	workers    sync.WaitGroup
	internalMu sync.Mutex
	finished   bool

	scopedConfigurations       map[configCacheKey]any
	scopedConfigurationInputs  map[configCacheKey]*evaluatedValue
	acquisitions               map[acquisitionKey]*acquisitionSlot
	priorConfigurationBindings map[string]bool
	priorScopeLibraries        map[string]map[string]*Library
	onPlanEvent                func(PlanEvent)
}

func (op *operationContext) emitPlanEvent(ev PlanEvent) {
	if op == nil || op.onPlanEvent == nil {
		return
	}
	op.onPlanEvent(ev)
}

func newOperationContext(ctx context.Context) *operationContext {
	ctx, cancel := context.WithCancel(ctx)
	return &operationContext{ctx: ctx, cancel: cancel, done: make(chan struct{})}
}

func (op *operationContext) finish() {
	op.once.Do(func() {
		op.internalMu.Lock()
		op.finished = true
		op.cancel()
		op.internalMu.Unlock()
		op.workers.Wait()
		close(op.done)
	})
}

func (slot *acquisitionSlot) wait(ctx context.Context) (*evaluatedValue, error) {
	select {
	case <-slot.done:
		return slot.value, slot.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (op *operationContext) startAcquisition(
	waitCtx context.Context,
	key acquisitionKey,
	run func(context.Context) (*evaluatedValue, error),
) (*acquisitionSlot, error) {
	if err := waitCtx.Err(); err != nil {
		return nil, err
	}
	op.internalMu.Lock()
	if op.finished {
		err := op.ctx.Err()
		op.internalMu.Unlock()
		if err == nil {
			err = context.Canceled
		}
		return nil, err
	}
	if op.acquisitions == nil {
		op.acquisitions = map[acquisitionKey]*acquisitionSlot{}
	}
	slot, exists := op.acquisitions[key]
	if !exists {
		if err := op.ctx.Err(); err != nil {
			op.internalMu.Unlock()
			return nil, err
		}
		slot = &acquisitionSlot{done: make(chan struct{})}
		op.acquisitions[key] = slot
		op.workers.Go(func() {
			defer close(slot.done)
			start := time.Now()
			op.emitPlanEvent(PlanEvent{
				Address: key.address,
				Kind:    NodeDataSource,
				Op:      PlanOpRead,
				Stage:   StageStart,
				Time:    start,
			})
			val, err := guard("reading data source", true, func() (*evaluatedValue, error) {
				return run(op.ctx)
			})
			slot.value = val
			slot.err = err
			stage := StageDone
			if err != nil {
				stage = StageFail
			}
			op.emitPlanEvent(PlanEvent{
				Address: key.address,
				Kind:    NodeDataSource,
				Op:      PlanOpRead,
				Stage:   stage,
				Elapsed: time.Since(start),
				Err:     err,
			})
		})
	}
	op.internalMu.Unlock()
	return slot, nil
}

func (op *operationContext) startDataRead(
	ctx context.Context, node *Node, address string, generation uint64,
	source DataSourceRegistration, receiver, config any,
) (*acquisitionSlot, error) {
	key := acquisitionKey{address: address, binding: bindingLabel(node), generation: generation}
	return op.startAcquisition(ctx, key, func(readCtx context.Context) (*evaluatedValue, error) {
		if node.Timeout > 0 {
			var cancel context.CancelFunc
			readCtx, cancel = context.WithTimeout(readCtx, node.Timeout)
			defer cancel()
		}
		outputs, err := callDataSourceRead(readCtx, source, receiver, config)
		if err != nil {
			blameLibrary(err, node.Alias)
			return nil, diagnostic.Context("read", err)
		}
		if outputs == nil {
			outputs = map[string]any{}
		}
		return newEvaluatedValue(outputs)
	})
}

func (op *operationContext) readData(
	ctx context.Context, node *Node, address string, generation uint64,
	source DataSourceRegistration, receiver, config any,
) (*evaluatedValue, error) {
	slot, err := op.startDataRead(ctx, node, address, generation, source, receiver, config)
	if err != nil {
		return nil, err
	}
	return slot.wait(ctx)
}

func (op *operationContext) storeScopedConfiguration(key configCacheKey, value any) {
	op.internalMu.Lock()
	defer op.internalMu.Unlock()
	if op.scopedConfigurations == nil {
		op.scopedConfigurations = map[configCacheKey]any{}
	}
	op.scopedConfigurations[key] = value
}

func (op *operationContext) scopedConfiguration(key configCacheKey) (any, bool) {
	op.internalMu.Lock()
	defer op.internalMu.Unlock()
	v, ok := op.scopedConfigurations[key]
	return v, ok
}

func (op *operationContext) storeScopedConfigurationInput(
	key configCacheKey, value *evaluatedValue,
) {
	op.internalMu.Lock()
	defer op.internalMu.Unlock()
	if op.scopedConfigurationInputs == nil {
		op.scopedConfigurationInputs = map[configCacheKey]*evaluatedValue{}
	}
	op.scopedConfigurationInputs[key] = value
}

func (op *operationContext) scopedConfigurationInput(
	key configCacheKey,
) (*evaluatedValue, bool) {
	op.internalMu.Lock()
	defer op.internalMu.Unlock()
	v, ok := op.scopedConfigurationInputs[key]
	return v, ok
}

func (op *operationContext) storeInternalConfiguration(addr string, value any) {
	op.storeScopedConfiguration(configCacheKey{address: addr, view: "desired"}, value)
}

func (op *operationContext) storeInternalConfigurationInput(addr string, value *evaluatedValue) {
	op.storeScopedConfigurationInput(configCacheKey{address: addr, view: "desired"}, value)
}

func (op *operationContext) internalConfiguration(addr string) (any, bool) {
	return op.scopedConfiguration(configCacheKey{address: addr, view: "desired"})
}

func (op *operationContext) internalConfigurationInput(addr string) (*evaluatedValue, bool) {
	return op.scopedConfigurationInput(configCacheKey{address: addr, view: "desired"})
}

func (op *operationContext) storePriorInternalConfiguration(addr string, value any) {
	op.storeScopedConfiguration(configCacheKey{address: addr, view: "prior"}, value)
}

func (op *operationContext) priorInternalConfiguration(addr string) (any, bool) {
	return op.scopedConfiguration(configCacheKey{address: addr, view: "prior"})
}

func (op *operationContext) markPriorConfigurationBinding(addr string) {
	op.internalMu.Lock()
	defer op.internalMu.Unlock()
	if op.priorConfigurationBindings == nil {
		op.priorConfigurationBindings = map[string]bool{}
	}
	op.priorConfigurationBindings[addr] = true
}

func (op *operationContext) hasPriorConfigurationBinding(addr string) bool {
	op.internalMu.Lock()
	defer op.internalMu.Unlock()
	return op.priorConfigurationBindings[addr]
}

func (op *operationContext) storePriorScopeLibraries(owner string, libs map[string]*Library) {
	op.internalMu.Lock()
	defer op.internalMu.Unlock()
	if op.priorScopeLibraries == nil {
		op.priorScopeLibraries = map[string]map[string]*Library{}
	}
	op.priorScopeLibraries[owner] = libs
}

func (op *operationContext) priorScopeLibraryMap(owner string) map[string]*Library {
	op.internalMu.Lock()
	defer op.internalMu.Unlock()
	return op.priorScopeLibraries[owner]
}

func lookupGeneration(mutatedUpstreams map[string]bool, dependencies []string) uint64 {
	for _, dep := range dependencies {
		if mutatedUpstreams[dep] {
			return 1
		}
	}
	return 0
}
