package factorycli

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/sdk/state"
)

func TestStateGCProtectsReadableHistory(t *testing.T) {
	t.Run("corrupt current snapshot prevents deletion", func(t *testing.T) {
		store, good := newStateMutationStore(t, "action.example")
		snap, err := store.Current()
		require.NoError(t, err)
		current, err := store.Write(snap)
		require.NoError(t, err)
		require.NoError(t, store.SetCurrent(current))

		file := filepath.Join(
			store.Root, store.Factory, store.Stack(), "snapshots", current+".json.enc",
		)
		require.NoError(t, os.Truncate(file, 0))
		_, err = store.Current()
		require.Error(t, err)
		_, err = store.Get(good)
		require.NoError(t, err)

		_, err = gcStateMetadata(stateMetadata{Store: store, Stack: "dev"}, 0)
		require.Error(t, err)
		_, err = store.Get(good)
		assert.NoError(t, err)
	})

	t.Run("backend read error prevents deletion", func(t *testing.T) {
		readErr := errors.New("storage timeout")
		backend := &gcReadFailBackend{
			stateGCBackend: stateGCBackend{
				revisions: []string{"rev-1", "rev-2"},
				current:   "rev-2",
				deletes:   []string{},
				lock:      &stateGCLock{},
			},
			getErr: readErr,
		}
		_, err := gcStateMetadata(stateMetadata{Store: backend, Stack: "dev"}, 0)
		require.ErrorIs(t, err, readErr)
		assert.Empty(t, backend.deletes)
	})

	t.Run("valid current snapshot allows deletion", func(t *testing.T) {
		store, older := newStateMutationStore(t, "action.example")
		snap, err := store.Current()
		require.NoError(t, err)
		current, err := store.Write(snap)
		require.NoError(t, err)
		require.NoError(t, store.SetCurrent(current))

		res, err := gcStateMetadata(stateMetadata{Store: store, Stack: "dev"}, 0)
		require.NoError(t, err)
		assert.Equal(t, 1, res.Deleted)
		assert.Equal(t, 1, res.Kept)
		_, err = store.Get(older)
		assert.Error(t, err)
		_, err = store.Get(current)
		assert.NoError(t, err)
	})
}

type gcReadFailBackend struct {
	stateGCBackend
	getErr error
}

func (b *gcReadFailBackend) Stack() string {
	return "dev"
}

func (b *gcReadFailBackend) Get(string) (*state.Snapshot, error) {
	return nil, b.getErr
}
