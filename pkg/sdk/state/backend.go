package state

import (
	"context"
	"errors"
	"fmt"
)

// Backend is the contract a state backend satisfies. The runtime reads
// and writes snapshots through it; concrete implementations decide
// where the bytes live. Apply and refresh acquire the stack's
// lock through Lock and release it through the returned Lock value.
// Plan never locks or writes state, but backend initialization may create
// a bucket when bootstrap is configured. ForceUnlock is the escape hatch
// for a leaked lock.
type Backend interface {
	Stack() string
	Current(ctx context.Context) (*Snapshot, error)
	CurrentRev(ctx context.Context) (string, error)
	Get(ctx context.Context, rev string) (*Snapshot, error)
	Write(ctx context.Context, snap *Snapshot) (string, error)
	SetCurrent(ctx context.Context, rev string) error
	// List returns snapshot revisions from oldest to newest.
	List(ctx context.Context) ([]string, error)
	Delete(ctx context.Context, rev string) error
	Lock(ctx context.Context) (Lock, error)
	ForceUnlock(ctx context.Context) error
}

// Lock is a held exclusion on one stack. Callers must invoke
// Unlock; a leaked lock blocks future apply and refresh runs until an
// operator calls ForceUnlock.
type Lock interface {
	Unlock(ctx context.Context) error
}

// ErrNoCurrent is returned by Backend.Current and Backend.CurrentRev when
// no snapshot has been written for the stack yet.
var ErrNoCurrent = errors.New("no current snapshot")

// ReadSnapshot checks the stack before a caller uses a stored revision.
// Factory versions and content revisions can change between runs.
func ReadSnapshot(ctx context.Context, store Backend, rev string) (*Snapshot, error) {
	snap, err := store.Get(ctx, rev)
	if err != nil {
		return nil, err
	}
	if snap == nil {
		return nil, errors.New("backend returned a nil snapshot")
	}
	if stack := store.Stack(); snap.Stack != stack {
		return nil, fmt.Errorf("snapshot belongs to stack %q, expected %q", snap.Stack, stack)
	}
	return snap, nil
}
