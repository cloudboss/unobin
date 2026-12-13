package s3

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/encrypters"
	sdkstate "github.com/cloudboss/unobin/pkg/sdk/state"
)

func TestStoreLockRejectsCanceledContext(t *testing.T) {
	store, fake := testStore(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	lock, err := store.Lock(ctx)
	assert.ErrorIs(t, err, context.Canceled)
	_, exists := fake.object(testBucket, stackDir+"/lock")
	assert.False(t, exists)
	if lock != nil {
		require.NoError(t, lock.Unlock(t.Context()))
	}
}

func blockedStore(t *testing.T) (*Store, <-chan struct{}, func()) {
	t.Helper()
	started := make(chan struct{})
	released := make(chan struct{})
	start := sync.OnceFunc(func() { close(started) })
	release := sync.OnceFunc(func() { close(released) })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		start()
		select {
		case <-r.Context().Done():
		case <-released:
		}
		w.Header().Set("ETag", `"test"`)
	}))
	t.Cleanup(server.Close)
	t.Cleanup(release)
	store, err := NewStore(testClient(t, server.URL), testBucket, testPrefix, "",
		testFactory, testStack, encrypters.Noop{})
	require.NoError(t, err)
	return store, started, release
}

func TestStoreLockCancelsRequest(t *testing.T) {
	store, started, release := blockedStore(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		lock, err := store.Lock(ctx)
		if lock != nil {
			err = errors.Join(err, lock.Unlock(t.Context()))
		}
		result <- err
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("lock request did not start")
	}
	cancel()
	select {
	case err := <-result:
		assert.ErrorIs(t, err, context.Canceled)
	case <-time.After(2 * time.Second):
		release()
		err := <-result
		assert.ErrorIs(t, err, context.Canceled)
		t.Error("lock request did not stop after cancellation")
	}
}

func TestStoreLockHolderLookupHasDeadline(t *testing.T) {
	store, started, release := blockedStore(t)
	result := make(chan string, 1)
	go func() { result <- store.holderDescription() }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("holder request did not start")
	}
	select {
	case holder := <-result:
		assert.Empty(t, holder)
	case <-time.After(3 * time.Second):
		release()
		<-result
		t.Error("holder lookup did not stop at its deadline")
	}
}

func blockedAllStore(t *testing.T) (*Store, <-chan struct{}, *atomic.Int32, func()) {
	t.Helper()
	started := make(chan struct{})
	released := make(chan struct{})
	var calls atomic.Int32
	start := sync.OnceFunc(func() { close(started) })
	release := sync.OnceFunc(func() { close(released) })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		start()
		select {
		case <-r.Context().Done():
		case <-released:
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(server.Close)
	t.Cleanup(release)
	store, err := NewStore(testClient(t, server.URL), testBucket, testPrefix, "",
		testFactory, testStack, encrypters.Noop{})
	require.NoError(t, err)
	return store, started, &calls, release
}

func TestStoreOperationsCancelInFlight(t *testing.T) {
	snap := sdkstate.NewSnapshot(sdkstate.FactoryInfo{Name: testFactory}, testStack)
	const rev = "2026-01-01T00:00:00Z"
	ops := []struct {
		name string
		run  func(context.Context, *Store) error
	}{
		{"current", func(ctx context.Context, s *Store) error { _, err := s.Current(ctx); return err }},
		{"current-rev", func(ctx context.Context, s *Store) error {
			_, err := s.CurrentRev(ctx)
			return err
		}},
		{"get", func(ctx context.Context, s *Store) error { _, err := s.Get(ctx, rev); return err }},
		{"write", func(ctx context.Context, s *Store) error {
			_, err := s.Write(ctx, snap)
			return err
		}},
		{"set-current", func(ctx context.Context, s *Store) error { return s.SetCurrent(ctx, rev) }},
		{"list", func(ctx context.Context, s *Store) error { _, err := s.List(ctx); return err }},
		{"delete", func(ctx context.Context, s *Store) error { return s.Delete(ctx, rev) }},
		{"force-unlock", func(ctx context.Context, s *Store) error { return s.ForceUnlock(ctx) }},
		{"unlock", func(ctx context.Context, s *Store) error {
			lock := &s3Lock{store: s, key: s.key("lock"), etag: `"etag-1"`}
			return lock.Unlock(ctx)
		}},
	}

	for _, op := range ops {
		t.Run(op.name, func(t *testing.T) {
			store, started, _, release := blockedAllStore(t)
			defer release()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- op.run(ctx, store) }()
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("request did not start")
			}
			cancel()
			select {
			case err := <-done:
				assert.ErrorIs(t, err, context.Canceled)
			case <-time.After(2 * time.Second):
				release()
				err := <-done
				assert.ErrorIs(t, err, context.Canceled)
				t.Fatal("request did not stop after cancellation")
			}
		})
	}

	t.Run("pre-canceled skips RPC", func(t *testing.T) {
		store, _, calls, release := blockedAllStore(t)
		defer release()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		for _, op := range ops {
			assert.ErrorIs(t, op.run(ctx, store), context.Canceled, op.name)
		}
		assert.Zero(t, calls.Load())
	})
}
