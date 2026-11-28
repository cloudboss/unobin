package runtime

import (
	"context"
	"sync"
)

type operationContext struct {
	ctx        context.Context
	cancel     context.CancelFunc
	done       chan struct{}
	once       sync.Once
	internalMu sync.Mutex

	internalConfigurations      map[string]any
	internalConfigurationInputs map[string]*evaluatedValue
	priorInternalConfigurations map[string]any
	priorConfigurationBindings  map[string]bool
	priorScopeLibraries         map[string]map[string]*Library
}

func newOperationContext(ctx context.Context) *operationContext {
	ctx, cancel := context.WithCancel(ctx)
	return &operationContext{ctx: ctx, cancel: cancel, done: make(chan struct{})}
}

func (op *operationContext) finish() {
	op.once.Do(func() {
		op.cancel()
		close(op.done)
	})
}

func (op *operationContext) storeInternalConfiguration(addr string, value any) {
	op.internalMu.Lock()
	defer op.internalMu.Unlock()
	if op.internalConfigurations == nil {
		op.internalConfigurations = map[string]any{}
	}
	op.internalConfigurations[addr] = value
}

func (op *operationContext) storeInternalConfigurationInput(addr string, value *evaluatedValue) {
	op.internalMu.Lock()
	defer op.internalMu.Unlock()
	if op.internalConfigurationInputs == nil {
		op.internalConfigurationInputs = map[string]*evaluatedValue{}
	}
	op.internalConfigurationInputs[addr] = value
}

func (op *operationContext) internalConfiguration(addr string) (any, bool) {
	op.internalMu.Lock()
	defer op.internalMu.Unlock()
	v, ok := op.internalConfigurations[addr]
	return v, ok
}

func (op *operationContext) internalConfigurationInput(addr string) (*evaluatedValue, bool) {
	op.internalMu.Lock()
	defer op.internalMu.Unlock()
	v, ok := op.internalConfigurationInputs[addr]
	return v, ok
}

func (op *operationContext) storePriorInternalConfiguration(addr string, value any) {
	op.internalMu.Lock()
	defer op.internalMu.Unlock()
	if op.priorInternalConfigurations == nil {
		op.priorInternalConfigurations = map[string]any{}
	}
	op.priorInternalConfigurations[addr] = value
}

func (op *operationContext) priorInternalConfiguration(addr string) (any, bool) {
	op.internalMu.Lock()
	defer op.internalMu.Unlock()
	v, ok := op.priorInternalConfigurations[addr]
	return v, ok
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
