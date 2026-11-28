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
	internalConfigurationInputs map[string]map[string]any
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

func (op *operationContext) storeInternalConfigurationInput(addr string, value map[string]any) {
	op.internalMu.Lock()
	defer op.internalMu.Unlock()
	if op.internalConfigurationInputs == nil {
		op.internalConfigurationInputs = map[string]map[string]any{}
	}
	op.internalConfigurationInputs[addr] = cloneMap(value)
}

// internalConfiguration returns the decoded value of an internal
// configuration, or false when its node has not evaluated.
func (op *operationContext) internalConfiguration(addr string) (any, bool) {
	op.internalMu.Lock()
	defer op.internalMu.Unlock()
	v, ok := op.internalConfigurations[addr]
	return v, ok
}

func (op *operationContext) internalConfigurationInput(addr string) (map[string]any, bool) {
	op.internalMu.Lock()
	defer op.internalMu.Unlock()
	v, ok := op.internalConfigurationInputs[addr]
	return cloneMap(v), ok
}

func (op *operationContext) priorInternalConfiguration(addr string) (any, bool) {
	op.internalMu.Lock()
	defer op.internalMu.Unlock()
	v, ok := op.priorInternalConfigurations[addr]
	return v, ok
}
