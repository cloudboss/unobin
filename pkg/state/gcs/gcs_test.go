package gcs

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/encrypters"
	sdkencrypt "github.com/cloudboss/unobin/pkg/sdk/encrypt"
	sdkstate "github.com/cloudboss/unobin/pkg/sdk/state"
)

const (
	testBucket  = "test-bucket"
	testPrefix  = "unobin"
	testFactory = "cluster-deploy"
	testStack   = "default"
	stackDir    = testPrefix + "/" + testFactory + "/" + testStack
)

func sampleSnapshot() *sdkstate.Snapshot {
	return &sdkstate.Snapshot{
		FormatVersion: sdkstate.CurrentFormatVersion,
		Factory: sdkstate.FactoryInfo{
			Name:            testFactory,
			Version:         "v2.0.3",
			ContentRevision: "abc123def456",
		},
		Stack:       testStack,
		GeneratedAt: time.Date(2026, 4, 30, 12, 0, 0, 0, time.UTC),
		Entries: []*sdkstate.Entry{
			{
				Address:       "resource.main",
				Composite:     false,
				Category:      "resource",
				Binding:       &sdkstate.Binding{Alias: "gcp", Export: "network"},
				SchemaVersion: 1,
				Inputs:        map[string]any{"name": "prod"},
				Outputs:       map[string]any{"id": "network-abc"},
			},
		},
	}
}

func testStore(t *testing.T) (*Store, *fakeGCS) {
	t.Helper()
	return testStoreKMS(t, "")
}

func testStoreKMS(t *testing.T, kmsKeyName string) (*Store, *fakeGCS) {
	t.Helper()
	fake := newFakeGCS()
	store, err := NewStore(
		fake, testBucket, testPrefix, kmsKeyName, testFactory, testStack, encrypters.Noop{})
	require.NoError(t, err)
	return store, fake
}

func freezeClock(t *testing.T, at time.Time) {
	t.Helper()
	now = func() time.Time { return at }
	t.Cleanup(func() { now = time.Now })
}

func setKey(t *testing.T, envVar string) {
	t.Helper()
	key := make([]byte, 32)
	_, err := rand.Read(key)
	require.NoError(t, err)
	t.Setenv(envVar, base64.StdEncoding.EncodeToString(key))
}

func TestStoreRequiredArguments(t *testing.T) {
	fakeClient := newFakeGCS()
	enc := encrypters.Noop{}
	tests := []struct {
		name    string
		client  Client
		bucket  string
		factory string
		stack   string
		enc     sdkencrypt.Encrypter
		want    string
	}{
		{name: "missing client", bucket: "b", factory: "f", stack: "s", enc: enc,
			want: "client is required"},
		{name: "missing bucket", client: fakeClient, factory: "f", stack: "s", enc: enc,
			want: "bucket is required"},
		{name: "missing factory", client: fakeClient, bucket: "b", stack: "s", enc: enc,
			want: "factory is required"},
		{name: "missing stack", client: fakeClient, bucket: "b", factory: "f", enc: enc,
			want: "stack is required"},
		{name: "missing encrypter", client: fakeClient, bucket: "b", factory: "f", stack: "s",
			want: "encrypter is required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewStore(tt.client, tt.bucket, "", "", tt.factory, tt.stack, tt.enc)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)
		})
	}
}

func TestStorePathLayout(t *testing.T) {
	store, fake := testStore(t)
	rev, err := store.Write(t.Context(), sampleSnapshot())
	require.NoError(t, err)
	assert.Equal(t, testBucket, store.Bucket)
	assert.Contains(t, fake.objectKeys(), stackDir+"/snapshots/"+rev+".json.enc")
}

func TestStoreEmptyPrefix(t *testing.T) {
	fake := newFakeGCS()
	store, err := NewStore(
		fake, testBucket, "", "", testFactory, testStack, encrypters.Noop{})
	require.NoError(t, err)
	rev, err := store.Write(t.Context(), sampleSnapshot())
	require.NoError(t, err)
	assert.Contains(t, fake.objectKeys(), testFactory+"/"+testStack+"/snapshots/"+rev+".json.enc")
}

func TestStoreCurrentEmpty(t *testing.T) {
	store, _ := testStore(t)
	_, err := store.Current(t.Context())
	require.ErrorIs(t, err, sdkstate.ErrNoCurrent)
	_, err = store.CurrentRev(t.Context())
	require.ErrorIs(t, err, sdkstate.ErrNoCurrent)
}

func TestStoreRejectsCorruptCurrentRevision(t *testing.T) {
	store, _ := testStore(t)
	want, err := os.ReadFile("../testdata/current-revision.err")
	require.NoError(t, err)
	for _, body := range []string{"", " \t\n", "../other", "first\nsecond"} {
		_, err := store.client.putObject(
			t.Context(), store.key("current"), []byte(body), store.putOptions(false),
		)
		require.NoError(t, err)
		rev, err := store.CurrentRev(t.Context())
		require.Empty(t, rev)
		require.Error(t, err)
		assert.NotErrorIs(t, err, sdkstate.ErrNoCurrent)
		assert.Equal(t, string(want), err.Error()+"\n")
	}
}

func TestStoreWriteAndRead(t *testing.T) {
	store, _ := testStore(t)
	snap := sampleSnapshot()
	rev, err := store.Write(t.Context(), snap)
	require.NoError(t, err)
	require.NotEmpty(t, rev)

	got, err := store.Get(t.Context(), rev)
	require.NoError(t, err)
	assert.Equal(t, snap, got)
}

func TestStoreSetCurrent(t *testing.T) {
	store, _ := testStore(t)
	snap := sampleSnapshot()
	rev, err := store.Write(t.Context(), snap)
	require.NoError(t, err)
	require.NoError(t, store.SetCurrent(t.Context(), rev))

	gotRev, err := store.CurrentRev(t.Context())
	require.NoError(t, err)
	assert.Equal(t, rev, gotRev)

	got, err := store.Current(t.Context())
	require.NoError(t, err)
	assert.Equal(t, snap, got)
}

func TestStoreSetCurrentRejectsUnknownRev(t *testing.T) {
	store, _ := testStore(t)
	err := store.SetCurrent(t.Context(), "2026-01-01T00:00:00Z")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "set-current")
}

func TestStoreDelete(t *testing.T) {
	store, _ := testStore(t)
	rev, err := store.Write(t.Context(), sampleSnapshot())
	require.NoError(t, err)
	require.NoError(t, store.Delete(t.Context(), rev))
	_, err = store.Get(t.Context(), rev)
	require.Error(t, err)
	require.NoError(t, store.Delete(t.Context(), rev))
}

func TestStoreDistinctRevsWhenClockStandsStill(t *testing.T) {
	store, _ := testStore(t)
	frozen := time.Date(2026, 5, 1, 10, 0, 0, 123456789, time.UTC)
	freezeClock(t, frozen)
	first, err := store.Write(t.Context(), sampleSnapshot())
	require.NoError(t, err)
	second, err := store.Write(t.Context(), sampleSnapshot())
	require.NoError(t, err)
	third, err := store.Write(t.Context(), sampleSnapshot())
	require.NoError(t, err)
	assert.Equal(t, first+"_1", second)
	assert.Equal(t, first+"_2", third)
}

func TestStoreListChronological(t *testing.T) {
	store, _ := testStore(t)
	base := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	var want []string
	for i := range 3 {
		freezeClock(t, base.Add(time.Duration(i)*time.Second))
		rev, err := store.Write(t.Context(), sampleSnapshot())
		require.NoError(t, err)
		want = append(want, rev)
	}
	got, err := store.List(t.Context())
	require.NoError(t, err)
	assert.Equal(t, want, got)
}

func TestStoreCurrentSurvivesNewWrites(t *testing.T) {
	store, _ := testStore(t)
	first, err := store.Write(t.Context(), sampleSnapshot())
	require.NoError(t, err)
	require.NoError(t, store.SetCurrent(t.Context(), first))
	_, err = store.Write(t.Context(), sampleSnapshot())
	require.NoError(t, err)

	rev, err := store.CurrentRev(t.Context())
	require.NoError(t, err)
	assert.Equal(t, first, rev)
}

func TestStoreLockBlocksUntilUnlock(t *testing.T) {
	store, _ := testStore(t)
	first, err := store.Lock(context.Background())
	require.NoError(t, err)

	got := make(chan sdkstate.Lock, 1)
	errs := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		lock, err := store.Lock(ctx)
		if err != nil {
			errs <- err
			return
		}
		got <- lock
	}()

	select {
	case lock := <-got:
		_ = lock.Unlock(t.Context())
		t.Fatal("second lock acquired before first unlock")
	case err := <-errs:
		t.Fatalf("second lock failed before first unlock: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	require.NoError(t, first.Unlock(t.Context()))
	select {
	case lock := <-got:
		require.NoError(t, lock.Unlock(t.Context()))
	case err := <-errs:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("second lock did not acquire after unlock")
	}
}

func TestStoreLockContextErrorNamesHolder(t *testing.T) {
	store, _ := testStore(t)
	lock, err := store.Lock(context.Background())
	require.NoError(t, err)
	defer func() { _ = lock.Unlock(t.Context()) }()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	_, err = store.Lock(ctx)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "state locked by")
	assert.Contains(t, err.Error(), "state force-unlock")
}

func TestStoreForceUnlock(t *testing.T) {
	store, _ := testStore(t)
	_, err := store.Lock(context.Background())
	require.NoError(t, err)
	require.NoError(t, store.ForceUnlock(t.Context()))
	lock, err := store.Lock(context.Background())
	require.NoError(t, err)
	require.NoError(t, lock.Unlock(t.Context()))
}

func TestUnlockUsesRecordedGeneration(t *testing.T) {
	store, fake := testStore(t)
	lock, err := store.Lock(context.Background())
	require.NoError(t, err)
	fake.bumpGeneration(stackDir + "/lock")

	err = lock.Unlock(t.Context())
	require.ErrorIs(t, err, errPrecondition)
}

func TestStoreLockHonorsPreCanceledContext(t *testing.T) {
	store, fake := testStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := store.Lock(ctx)
	require.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, fake.recordedPuts())
}

type deadlineCheckingClient struct {
	Client
	sawDeadline bool
}

func (c *deadlineCheckingClient) getObject(ctx context.Context, key string) ([]byte, error) {
	_, c.sawDeadline = ctx.Deadline()
	return c.Client.getObject(ctx, key)
}

func TestStoreLockHolderDescriptionUsesTimeout(t *testing.T) {
	fake := newFakeGCS()
	wrapped := &deadlineCheckingClient{Client: fake}
	store, err := NewStore(
		wrapped, testBucket, testPrefix, "", testFactory, testStack, encrypters.Noop{},
	)
	require.NoError(t, err)

	lock, err := store.Lock(context.Background())
	require.NoError(t, err)
	defer func() { _ = lock.Unlock(t.Context()) }()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	_, err = store.Lock(ctx)
	require.Error(t, err)
	assert.True(t, wrapped.sawDeadline)
}

func TestKMSKeyNameOnEveryPut(t *testing.T) {
	keyName := "projects/p/locations/us/keyRings/r/cryptoKeys/k"
	store, fake := testStoreKMS(t, keyName)
	rev, err := store.Write(t.Context(), sampleSnapshot())
	require.NoError(t, err)
	require.NoError(t, store.SetCurrent(t.Context(), rev))
	lock, err := store.Lock(context.Background())
	require.NoError(t, err)
	require.NoError(t, lock.Unlock(t.Context()))

	puts := fake.recordedPuts()
	require.Len(t, puts, 3)
	for _, put := range puts {
		assert.Equal(t, keyName, put.kmsKeyName, "put of %s", put.key)
	}
}

func TestStoreWithEnvKeyEncrypter(t *testing.T) {
	setKey(t, "TEST_GCS_STATE_KEY")
	enc, err := encrypters.NewEnvKey("TEST_GCS_STATE_KEY")
	require.NoError(t, err)
	fake := newFakeGCS()
	store, err := NewStore(
		fake, testBucket, testPrefix, "", testFactory, testStack, enc)
	require.NoError(t, err)

	snap := sampleSnapshot()
	rev, err := store.Write(t.Context(), snap)
	require.NoError(t, err)
	got, err := store.Get(t.Context(), rev)
	require.NoError(t, err)
	assert.Equal(t, snap, got)

	body, ok := fake.object(stackDir + "/snapshots/" + rev + ".json.enc")
	require.True(t, ok)
	assert.NotContains(t, string(body), "network-abc")

	var env sdkstate.Envelope
	require.NoError(t, json.Unmarshal(body, &env))
	assert.Equal(t, sdkstate.PayloadTypeState, env.PayloadType)
	require.NotNil(t, env.Encrypter, "snapshot should record the key source that sealed it")
	assert.Equal(t, "env-key", env.Encrypter.Name)
	assert.Equal(t, "TEST_GCS_STATE_KEY", env.Encrypter.Body["env-var"])
}

func TestStoreRejectsPathTraversal(t *testing.T) {
	fake := newFakeGCS()
	prod, err := NewStore(
		fake, testBucket, testPrefix, "", testFactory, "prod", encrypters.Noop{},
	)
	require.NoError(t, err)
	prodRev, err := prod.Write(t.Context(), sampleSnapshot())
	require.NoError(t, err)

	staging, err := NewStore(
		fake, testBucket, testPrefix, "", testFactory, "staging", encrypters.Noop{},
	)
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
		_, err := NewStore(fake, testBucket, testPrefix, "", bad, "staging", encrypters.Noop{})
		require.Error(t, err, "bad factory %q", bad)
		_, err = NewStore(fake, testBucket, testPrefix, "", testFactory, bad, encrypters.Noop{})
		require.Error(t, err, "bad stack %q", bad)
	}
}

func TestSetCurrentUsesHeadObject(t *testing.T) {
	store, fake := testStore(t)
	rev, err := store.Write(t.Context(), sampleSnapshot())
	require.NoError(t, err)

	require.NoError(t, store.SetCurrent(t.Context(), rev))
	assert.Equal(t, 0, fake.gets)
	assert.Equal(t, 1, fake.heads)

	err = store.SetCurrent(t.Context(), "2026-01-01T00:00:00Z")
	require.ErrorIs(t, err, errNotFound)
	assert.Equal(t, 0, fake.gets)
	assert.Equal(t, 2, fake.heads)
}
