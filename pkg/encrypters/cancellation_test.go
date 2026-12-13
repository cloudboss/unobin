package encrypters

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func blockedHTTPHandler(t *testing.T) (http.HandlerFunc, <-chan struct{}, *atomic.Int32, func()) {
	t.Helper()
	started := make(chan struct{})
	released := make(chan struct{})
	var calls atomic.Int32
	start := sync.OnceFunc(func() { close(started) })
	release := sync.OnceFunc(func() { close(released) })
	handler := func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		start()
		select {
		case <-r.Context().Done():
		case <-released:
		}
		w.WriteHeader(http.StatusInternalServerError)
	}
	return handler, started, &calls, release
}

func assertCancelsInFlight(
	t *testing.T,
	started <-chan struct{},
	release func(),
	run func(context.Context) error,
) {
	t.Helper()
	defer release()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- run(ctx)
	}()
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
}

func TestKMSCancelsInFlightEncryptAndDecrypt(t *testing.T) {
	blob, err := json.Marshal(sealed{
		Version:      sealedVersion,
		EncryptedKey: []byte("wrapped-key"),
		Payload:      []byte("123456789012payload"),
	})
	require.NoError(t, err)

	t.Run("encrypt", func(t *testing.T) {
		handler, started, _, release := blockedHTTPHandler(t)
		srv := httptest.NewServer(handler)
		t.Cleanup(srv.Close)
		enc, err := NewKMS(testClient(t, srv.URL), "alias/unobin-state", nil)
		require.NoError(t, err)
		assertCancelsInFlight(t, started, release, func(ctx context.Context) error {
			_, err := enc.Encrypt(ctx, []byte("payload"))
			return err
		})
	})

	t.Run("decrypt", func(t *testing.T) {
		handler, started, _, release := blockedHTTPHandler(t)
		srv := httptest.NewServer(handler)
		t.Cleanup(srv.Close)
		enc, err := NewKMS(testClient(t, srv.URL), "alias/unobin-state", nil)
		require.NoError(t, err)
		assertCancelsInFlight(t, started, release, func(ctx context.Context) error {
			_, err := enc.Decrypt(ctx, blob)
			return err
		})
	})

	t.Run("pre-canceled skips RPC", func(t *testing.T) {
		handler, _, calls, release := blockedHTTPHandler(t)
		srv := httptest.NewServer(handler)
		t.Cleanup(srv.Close)
		t.Cleanup(release)
		enc, err := NewKMS(testClient(t, srv.URL), "alias/unobin-state", nil)
		require.NoError(t, err)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err = enc.Encrypt(ctx, []byte("payload"))
		assert.ErrorIs(t, err, context.Canceled)
		_, err = enc.Decrypt(ctx, blob)
		assert.ErrorIs(t, err, context.Canceled)
		assert.Zero(t, calls.Load())
	})
}

func TestGCPKMSCancelsInFlightEncryptAndDecrypt(t *testing.T) {
	blob, err := json.Marshal(gcpKMSSealed{
		Version:      gcpKMSSealedVersion,
		EncryptedKey: []byte("wrapped-key"),
		Payload:      []byte("123456789012payload"),
	})
	require.NoError(t, err)

	t.Run("encrypt", func(t *testing.T) {
		handler, started, _, release := blockedHTTPHandler(t)
		enc, err := NewGCPKMS(newTestGCPKMSRESTClient(t, handler), testGCPKMSKeyID, nil)
		require.NoError(t, err)
		assertCancelsInFlight(t, started, release, func(ctx context.Context) error {
			_, err := enc.Encrypt(ctx, []byte("payload"))
			return err
		})
	})

	t.Run("decrypt", func(t *testing.T) {
		handler, started, _, release := blockedHTTPHandler(t)
		enc, err := NewGCPKMS(newTestGCPKMSRESTClient(t, handler), testGCPKMSKeyID, nil)
		require.NoError(t, err)
		assertCancelsInFlight(t, started, release, func(ctx context.Context) error {
			_, err := enc.Decrypt(ctx, blob)
			return err
		})
	})

	t.Run("pre-canceled skips RPC", func(t *testing.T) {
		handler, _, calls, release := blockedHTTPHandler(t)
		enc, err := NewGCPKMS(newTestGCPKMSRESTClient(t, handler), testGCPKMSKeyID, nil)
		require.NoError(t, err)
		t.Cleanup(release)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err = enc.Encrypt(ctx, []byte("payload"))
		assert.ErrorIs(t, err, context.Canceled)
		_, err = enc.Decrypt(ctx, blob)
		assert.ErrorIs(t, err, context.Canceled)
		assert.Zero(t, calls.Load())
	})
}

func TestLocalEncryptersHonorCanceledContext(t *testing.T) {
	setKey(t, "UB_CANCEL_KEY")
	envEnc, err := NewEnvKey("UB_CANCEL_KEY")
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err = Noop{}.Encrypt(ctx, []byte("hello"))
	assert.ErrorIs(t, err, context.Canceled)
	_, err = Noop{}.Decrypt(ctx, []byte("hello"))
	assert.ErrorIs(t, err, context.Canceled)

	_, err = envEnc.Encrypt(ctx, []byte("hello"))
	assert.ErrorIs(t, err, context.Canceled)
	_, err = envEnc.Decrypt(ctx, []byte("hello"))
	assert.ErrorIs(t, err, context.Canceled)

	_, err = Encrypters()[NoopName].New(ctx, nil, nil)
	assert.ErrorIs(t, err, context.Canceled)
	_, err = Encrypters()[EnvKeyName].New(ctx, &EnvKeyConfig{EnvVar: "UB_CANCEL_KEY"}, nil)
	assert.ErrorIs(t, err, context.Canceled)
}
