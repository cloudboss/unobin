package runtime

import (
	"context"
	"errors"
	"time"

	"github.com/cloudboss/unobin/pkg/diagnostic"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

const (
	defaultStatePersistTimeout = 60 * time.Second
	defaultStateUnlockTimeout  = 30 * time.Second
)

type StateUnlockError struct {
	Cause error
}

func (e *StateUnlockError) Error() string {
	return "release lock: " + e.Cause.Error()
}

func (e *StateUnlockError) Unwrap() error {
	return e.Cause
}

func (e *StateUnlockError) Diagnostics() []diagnostic.Diagnostic {
	return []diagnostic.Diagnostic{{
		Code:     "unobin.state.unlock",
		Severity: diagnostic.SeverityError,
		Message:  e.Error(),
	}}
}

func detachedTimeoutContext(
	ctx context.Context, timeout time.Duration,
) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), timeout)
}

func AcquireStateLock(
	ctx context.Context,
	store state.Backend,
) (func(error) error, error) {
	return acquireStateLock(ctx, store, defaultStateUnlockTimeout)
}

func acquireStateLock(
	ctx context.Context,
	store state.Backend,
	unlockTimeout time.Duration,
) (func(error) error, error) {
	if store == nil {
		return nil, errors.New("state store is required")
	}
	if unlockTimeout <= 0 {
		unlockTimeout = defaultStateUnlockTimeout
	}
	lock, err := store.Lock(ctx)
	if err != nil {
		return nil, diagnostic.Context("acquire lock", err)
	}
	if lock == nil {
		return nil, errors.New("acquire lock: backend returned a nil lock")
	}
	return func(operationErr error) error {
		unlockCtx, cancel := detachedTimeoutContext(ctx, unlockTimeout)
		defer cancel()
		unlockErr := lock.Unlock(unlockCtx)
		if unlockErr == nil {
			return operationErr
		}
		return errors.Join(operationErr, &StateUnlockError{Cause: unlockErr})
	}, nil
}

func checkedCurrentRevision(ctx context.Context, store state.Backend) (string, error) {
	revision, err := store.CurrentRev(ctx)
	if errors.Is(err, state.ErrNoCurrent) {
		return "", nil
	}
	if err != nil {
		return "", diagnostic.Context("current revision", err)
	}
	return revision, nil
}
