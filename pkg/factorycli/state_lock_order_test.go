package factorycli

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/sdk/state"
)

type lockOrderStore struct {
	rev      string
	unlocked bool
	events   []string
}

type lockOrderLock struct {
	store *lockOrderStore
}

func (l *lockOrderLock) Unlock(context.Context) error {
	l.store.unlocked = true
	l.store.events = append(l.store.events, "unlock")
	return nil
}

func (s *lockOrderStore) Stack() string { return "dev" }
func (s *lockOrderStore) Current(context.Context) (*state.Snapshot, error) {
	return nil, state.ErrNoCurrent
}
func (s *lockOrderStore) Get(_ context.Context, rev string) (*state.Snapshot, error) {
	s.events = append(s.events, "get "+rev)
	return &state.Snapshot{Stack: s.Stack()}, nil
}
func (s *lockOrderStore) Write(context.Context, *state.Snapshot) (string, error) {
	return "", errors.New("unused")
}
func (s *lockOrderStore) SetCurrent(context.Context, string) error { return nil }
func (s *lockOrderStore) List(context.Context) ([]string, error)   { return nil, nil }
func (s *lockOrderStore) Delete(context.Context, string) error     { return nil }
func (s *lockOrderStore) ForceUnlock(context.Context) error        { return nil }
func (s *lockOrderStore) Lock(context.Context) (state.Lock, error) {
	s.events = append(s.events, "lock")
	return &lockOrderLock{store: s}, nil
}

func (s *lockOrderStore) CurrentRev(context.Context) (string, error) {
	if s.unlocked {
		s.events = append(s.events, "current-after-unlock")
	} else {
		s.events = append(s.events, "current-while-locked")
	}
	return s.rev, nil
}

func TestRunLockedStateMutationChecksRevisionBeforeUnlock(t *testing.T) {
	store := &lockOrderStore{rev: "rev-1"}
	recovered, err := runLockedStateMutation(
		context.Background(),
		store,
		func(*state.Snapshot) (*string, error) {
			store.rev = "rev-2"
			return nil, errors.New("ambiguous write failure")
		},
		func(rev string) *string { return &rev },
	)
	require.Error(t, err)
	require.NotNil(t, recovered)
	assert.Equal(t, "rev-2", *recovered)
	assert.Equal(t, []string{
		"lock",
		"current-while-locked",
		"get rev-1",
		"current-while-locked",
		"unlock",
	}, store.events)
}
