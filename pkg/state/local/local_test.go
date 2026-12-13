package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/encrypters"
	sdkstate "github.com/cloudboss/unobin/pkg/sdk/state"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := NewStore(t.TempDir(), "cluster-deploy", "prod-east-alpha", encrypters.Noop{})
	require.NoError(t, err)
	return s
}

func TestStorePathLayout(t *testing.T) {
	root := t.TempDir()
	s, err := NewStore(root, "cluster-deploy", "prod", encrypters.Noop{})
	require.NoError(t, err)
	require.Equal(t, root, s.Root)
	require.Equal(t, "cluster-deploy", s.Factory)
	require.Equal(t, "prod", s.Stack())

	rev, err := s.Write(t.Context(), sampleSnapshot())
	require.NoError(t, err)
	wantPath := filepath.Join(root, "cluster-deploy", "prod", "snapshots", rev+".json.enc")
	_, err = os.Stat(wantPath)
	require.NoError(t, err)
}

func TestStoreRequiresStackAndDeployment(t *testing.T) {
	root := t.TempDir()
	_, err := NewStore(root, "", "prod", encrypters.Noop{})
	require.Error(t, err)
	_, err = NewStore(root, "stack", "", encrypters.Noop{})
	require.Error(t, err)
}

func TestStoreRequiresEncrypter(t *testing.T) {
	_, err := NewStore(t.TempDir(), "stack", "prod", nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "encrypter")
}

func TestStoreSiblingDeploymentsIsolated(t *testing.T) {
	root := t.TempDir()
	a, err := NewStore(root, "stack", "prod", encrypters.Noop{})
	require.NoError(t, err)
	b, err := NewStore(root, "stack", "staging", encrypters.Noop{})
	require.NoError(t, err)

	prodSnap := sampleSnapshot()
	prodSnap.Stack = "prod"
	rev, err := a.Write(t.Context(), prodSnap)
	require.NoError(t, err)
	require.NoError(t, a.SetCurrent(t.Context(), rev))

	_, err = b.Current(t.Context())
	require.True(t, errors.Is(err, sdkstate.ErrNoCurrent))
}

func TestStoreCurrentEmpty(t *testing.T) {
	s := newStore(t)
	_, err := s.Current(t.Context())
	require.True(t, errors.Is(err, sdkstate.ErrNoCurrent))
}

func TestStoreRejectsCorruptCurrentRevision(t *testing.T) {
	store := newStore(t)
	want, err := os.ReadFile("../testdata/current-revision.err")
	require.NoError(t, err)
	for _, body := range []string{"", " \t\n", "../other", "first\nsecond"} {
		err := os.WriteFile(filepath.Join(store.dir, "current"), []byte(body), 0o600)
		require.NoError(t, err)
		rev, err := store.CurrentRev(t.Context())
		require.Empty(t, rev)
		require.Error(t, err)
		assert.NotErrorIs(t, err, sdkstate.ErrNoCurrent)
		assert.Equal(t, string(want), err.Error()+"\n")
	}
}

func TestStoreReportsUnsyncedSnapshot(t *testing.T) {
	store := newStore(t)
	first, err := store.Write(t.Context(), sampleSnapshot())
	require.NoError(t, err)
	require.NoError(t, store.SetCurrent(t.Context(), first))
	dir := filepath.Join(store.dir, "snapshots")
	require.NoError(t, os.Chmod(dir, 0o300))
	t.Cleanup(func() { require.NoError(t, os.Chmod(dir, 0o700)) })
	if _, err := os.ReadDir(dir); !errors.Is(err, os.ErrPermission) {
		t.Skip("directory permissions are not enforced")
	}
	snap := sampleSnapshot()
	snap.Factory.Version = "next"
	rev, err := store.Write(t.Context(), snap)
	require.ErrorIs(t, err, os.ErrPermission)
	got, err := store.Get(t.Context(), rev)
	require.NoError(t, err)
	require.Equal(t, snap, got)
	current, err := store.Current(t.Context())
	require.NoError(t, err)
	want, err := os.ReadFile("testdata/unsynced.txt")
	require.NoError(t, err)
	assert.Equal(t, string(want), fmt.Sprintln(current.Factory.Version, got.Factory.Version))
}

func TestStoreWriteAndRead(t *testing.T) {
	s := newStore(t)
	snap := sampleSnapshot()

	rev, err := s.Write(t.Context(), snap)
	require.NoError(t, err)
	require.NotEmpty(t, rev)

	got, err := s.Get(t.Context(), rev)
	require.NoError(t, err)
	require.Equal(t, snap, got)
}

func TestStoreSetCurrent(t *testing.T) {
	s := newStore(t)
	snap := sampleSnapshot()

	rev, err := s.Write(t.Context(), snap)
	require.NoError(t, err)
	require.NoError(t, s.SetCurrent(t.Context(), rev))

	gotRev, err := s.CurrentRev(t.Context())
	require.NoError(t, err)
	require.Equal(t, rev, gotRev)

	got, err := s.Current(t.Context())
	require.NoError(t, err)
	require.Equal(t, snap, got)
}

func TestStoreSetCurrentRejectsUnknownRev(t *testing.T) {
	s := newStore(t)
	err := s.SetCurrent(t.Context(), "2026-05-01T00:00:00Z")
	require.Error(t, err)
}

func TestStoreDelete(t *testing.T) {
	s := newStore(t)
	rev, err := s.Write(t.Context(), sampleSnapshot())
	require.NoError(t, err)

	require.NoError(t, s.Delete(t.Context(), rev))
	_, err = s.Get(t.Context(), rev)
	require.Error(t, err)

	require.NoError(t, s.Delete(t.Context(), rev), "deleting an absent rev should be a no-op")
}

func TestStoreSameContentDistinctRevs(t *testing.T) {
	s := newStore(t)
	snap := sampleSnapshot()

	a, err := s.Write(t.Context(), snap)
	require.NoError(t, err)
	b, err := s.Write(t.Context(), snap)
	require.NoError(t, err)
	require.NotEqual(t, a, b, "two writes should yield two distinct revs")
}

func TestStoreDistinctRevsWhenClockStandsStill(t *testing.T) {
	frozen := time.Date(2026, 5, 12, 15, 30, 0, 0, time.UTC)
	t.Cleanup(func() { now = time.Now })
	now = func() time.Time { return frozen }

	s := newStore(t)
	seen := map[string]bool{}
	for range 5 {
		rev, err := s.Write(t.Context(), sampleSnapshot())
		require.NoError(t, err)
		require.False(t, seen[rev], "rev %q reused while clock was frozen", rev)
		seen[rev] = true
	}

	require.Equal(t, []string{
		frozen.Format(time.RFC3339Nano),
		frozen.Format(time.RFC3339Nano) + "_1",
		frozen.Format(time.RFC3339Nano) + "_2",
		frozen.Format(time.RFC3339Nano) + "_3",
		frozen.Format(time.RFC3339Nano) + "_4",
	}, mustList(t, s))
}

func TestStoreListChronological(t *testing.T) {
	s := newStore(t)
	require.Empty(t, mustList(t, s))

	first := sampleSnapshot()
	first.Stack = "first"
	a, err := s.Write(t.Context(), first)
	require.NoError(t, err)

	second := sampleSnapshot()
	second.Stack = "second"
	b, err := s.Write(t.Context(), second)
	require.NoError(t, err)

	got := mustList(t, s)
	require.Equal(t, []string{a, b}, got, "List should return revs in chronological order")
}

func TestStoreCurrentSurvivesNewWrites(t *testing.T) {
	s := newStore(t)

	first := sampleSnapshot()
	first.Factory.Version = "first"
	rev, err := s.Write(t.Context(), first)
	require.NoError(t, err)
	require.NoError(t, s.SetCurrent(t.Context(), rev))

	second := sampleSnapshot()
	second.Factory.Version = "second"
	_, err = s.Write(t.Context(), second)
	require.NoError(t, err)

	got, err := s.Current(t.Context())
	require.NoError(t, err)
	require.Equal(t, first, got)
}

func mustList(t *testing.T, s *Store) []string {
	t.Helper()
	got, err := s.List(t.Context())
	require.NoError(t, err)
	return got
}

func TestStoreWithEnvKeyEncrypter(t *testing.T) {
	setKey(t, "UB_TEST_KEY")
	enc, err := encrypters.NewEnvKey("UB_TEST_KEY")
	require.NoError(t, err)

	s, err := NewStore(t.TempDir(), "stack", "prod", enc)
	require.NoError(t, err)

	snap := sampleSnapshot()
	rev, err := s.Write(t.Context(), snap)
	require.NoError(t, err)

	onDisk, err := os.ReadFile(filepath.Join(s.dir, "snapshots", rev+".json.enc"))
	require.NoError(t, err)
	require.NotContains(t, string(onDisk), "cluster-deploy")
	require.NotContains(t, string(onDisk), "vpc-abc")

	var env sdkstate.Envelope
	require.NoError(t, json.Unmarshal(onDisk, &env))
	require.Equal(t, sdkstate.PayloadTypeState, env.PayloadType)
	require.NotNil(t, env.Encrypter, "snapshot should record the key source that sealed it")
	require.Equal(t, "env-key", env.Encrypter.Name)
	require.Equal(t, "UB_TEST_KEY", env.Encrypter.Body["env-var"])

	got, err := s.Get(t.Context(), rev)
	require.NoError(t, err)
	require.Equal(t, snap, got)
}

func TestStoreLockExcludesSecondHolder(t *testing.T) {
	s := newStore(t)
	first, err := s.Lock(context.Background())
	require.NoError(t, err)
	t.Cleanup(func() { _ = first.Unlock(t.Context()) })

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err = s.Lock(ctx)
	require.Error(t, err)
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestStoreLockReacquiresAfterUnlock(t *testing.T) {
	s := newStore(t)
	first, err := s.Lock(context.Background())
	require.NoError(t, err)
	require.NoError(t, first.Unlock(t.Context()))

	second, err := s.Lock(context.Background())
	require.NoError(t, err)
	require.NoError(t, second.Unlock(t.Context()))
}

func TestStoreLockBlocksUntilReleased(t *testing.T) {
	s := newStore(t)
	first, err := s.Lock(context.Background())
	require.NoError(t, err)

	got := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		l, err := s.Lock(ctx)
		if err == nil {
			_ = l.Unlock(t.Context())
		}
		got <- err
	}()

	time.Sleep(100 * time.Millisecond)
	require.NoError(t, first.Unlock(t.Context()))

	select {
	case err := <-got:
		require.NoError(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("second Lock did not return after first released")
	}
}

func TestStoreForceUnlockClearsLock(t *testing.T) {
	s := newStore(t)
	_, err := s.Lock(context.Background())
	require.NoError(t, err)

	require.NoError(t, s.ForceUnlock(t.Context()))

	again, err := s.Lock(context.Background())
	require.NoError(t, err)
	require.NoError(t, again.Unlock(t.Context()))
}

func TestStoreUnlockDoesNotDeleteNewHoldersLock(t *testing.T) {
	s := newStore(t)
	first, err := s.Lock(context.Background())
	require.NoError(t, err)

	require.NoError(t, s.ForceUnlock(t.Context()))
	second, err := s.Lock(context.Background())
	require.NoError(t, err)

	err = first.Unlock(t.Context())
	require.Error(t, err)

	_, statErr := os.Stat(filepath.Join(s.dir, "lock"))
	assert.NoError(t, statErr, "stale Unlock must not remove the new holder's lock")
	require.NoError(t, second.Unlock(t.Context()))
}

func TestStoreLockHonorsPreCanceledContext(t *testing.T) {
	s := newStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := s.Lock(ctx)
	require.ErrorIs(t, err, context.Canceled)
	_, statErr := os.Stat(filepath.Join(s.dir, "lock"))
	assert.True(t, errors.Is(statErr, os.ErrNotExist))
}

func TestStoreWriteConcurrentSameTimestampDoesNotOverwrite(t *testing.T) {
	s := newStore(t)
	fixed := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	now = func() time.Time { return fixed }
	t.Cleanup(func() { now = time.Now })

	const writers = 8
	revs := make([]string, writers)
	errs := make([]error, writers)
	var wg sync.WaitGroup
	for i := range writers {
		wg.Go(func() {
			snap := sampleSnapshot()
			snap.Stack = fmt.Sprintf("stack-%d", i)
			revs[i], errs[i] = s.Write(t.Context(), snap)
		})
	}
	wg.Wait()

	seen := map[string]int{}
	for i := range writers {
		require.NoError(t, errs[i])
		assert.NotContains(t, seen, revs[i], "concurrent writes collided on revision %s", revs[i])
		seen[revs[i]] = i
		got, err := s.Get(t.Context(), revs[i])
		require.NoError(t, err)
		assert.Equal(t, fmt.Sprintf("stack-%d", i), got.Stack)
	}
}

func TestStoreForceUnlockNoLockIsOK(t *testing.T) {
	s := newStore(t)
	require.NoError(t, s.ForceUnlock(t.Context()))
}

func TestStoreWrongKeyCantDecrypt(t *testing.T) {
	root := t.TempDir()

	setKey(t, "UB_TEST_KEY_A")
	encA, err := encrypters.NewEnvKey("UB_TEST_KEY_A")
	require.NoError(t, err)
	a, err := NewStore(root, "stack", "prod", encA)
	require.NoError(t, err)
	rev, err := a.Write(t.Context(), sampleSnapshot())
	require.NoError(t, err)

	setKey(t, "UB_TEST_KEY_B")
	encB, err := encrypters.NewEnvKey("UB_TEST_KEY_B")
	require.NoError(t, err)
	b, err := NewStore(root, "stack", "prod", encB)
	require.NoError(t, err)

	_, err = b.Get(t.Context(), rev)
	require.Error(t, err)
	require.Contains(t, err.Error(), "decrypt")
	require.Contains(t, err.Error(), "sealed with env-key env-var UB_TEST_KEY_A",
		"the error should say which key sealed the snapshot")
}

func TestStoreRejectsPathTraversal(t *testing.T) {
	root := t.TempDir()
	prod, err := NewStore(root, "stack", "prod", encrypters.Noop{})
	require.NoError(t, err)
	prodRev, err := prod.Write(t.Context(), sampleSnapshot())
	require.NoError(t, err)

	staging, err := NewStore(root, "stack", "staging", encrypters.Noop{})
	require.NoError(t, err)

	traversal := "../../prod/snapshots/" + prodRev
	for _, rev := range []string{"", ".", "..", "a/b", `a\b`, traversal} {
		t.Run("rev/"+rev, func(t *testing.T) {
			_, err := staging.Get(t.Context(), rev)
			require.Error(t, err)
			require.Error(t, staging.SetCurrent(t.Context(), rev))
			require.Error(t, staging.Delete(t.Context(), rev))
		})
	}

	got, err := prod.Get(t.Context(), prodRev)
	require.NoError(t, err)
	require.NotNil(t, got)

	for _, bad := range []string{".", "..", "a/b", `a\b`} {
		_, err := NewStore(root, bad, "staging", encrypters.Noop{})
		require.Error(t, err, "bad factory %q", bad)
		_, err = NewStore(root, "stack", bad, encrypters.Noop{})
		require.Error(t, err, "bad stack %q", bad)
	}
}

func TestStoreOperationsHonorCanceledContext(t *testing.T) {
	store := newStore(t)
	rev, err := store.Write(t.Context(), sampleSnapshot())
	require.NoError(t, err)
	require.NoError(t, store.SetCurrent(t.Context(), rev))
	lock, err := store.Lock(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { _ = lock.Unlock(context.Background()) })

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err = store.Current(ctx)
	require.ErrorIs(t, err, context.Canceled)
	_, err = store.CurrentRev(ctx)
	require.ErrorIs(t, err, context.Canceled)
	_, err = store.Get(ctx, rev)
	require.ErrorIs(t, err, context.Canceled)
	_, err = store.Write(ctx, sampleSnapshot())
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorIs(t, store.SetCurrent(ctx, rev), context.Canceled)
	_, err = store.List(ctx)
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorIs(t, store.Delete(ctx, rev), context.Canceled)
	require.ErrorIs(t, store.ForceUnlock(ctx), context.Canceled)
	require.ErrorIs(t, lock.Unlock(ctx), context.Canceled)

	// Canceled operations leave the snapshot and lock intact.
	got, err := store.Get(t.Context(), rev)
	require.NoError(t, err)
	require.NotNil(t, got)
	require.NoError(t, lock.Unlock(t.Context()))
}
