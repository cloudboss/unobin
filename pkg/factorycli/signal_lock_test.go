package factorycli

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/encrypters"
	"github.com/cloudboss/unobin/pkg/runtime"
	"github.com/cloudboss/unobin/pkg/state/local"
)

func TestStateOperationsCancelOnContext(t *testing.T) {
	store, err := local.NewStore(t.TempDir(), "appdeploy", "dev", encrypters.Noop{})
	require.NoError(t, err)

	lock, err := store.Lock(context.Background())
	require.NoError(t, err)
	defer func() { _ = lock.Unlock(t.Context()) }()

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	meta := stateMetadata{Store: store, Stack: "dev"}

	_, err = gcStateMetadataContext(canceledCtx, meta, 0)
	require.ErrorIs(t, err, context.Canceled)

	from, err := runtime.ParseEntryRef("resource.a")
	require.NoError(t, err)
	to, err := runtime.ParseEntryRef("resource.b")
	require.NoError(t, err)
	_, err = moveStateMetadataContext(canceledCtx, meta, &runtime.DAG{}, nil, from, to)
	require.ErrorIs(t, err, context.Canceled)

	_, err = removeStateMetadataContext(canceledCtx, meta, from)
	require.ErrorIs(t, err, context.Canceled)
}

func TestStartApplyBrowserCancelsWithParentContext(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	done := startApplyBrowser(parent, func(ctx context.Context, _ string) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}, "http://127.0.0.1:1234/tok/")

	<-started
	cancel()

	select {
	case notice := <-done:
		assert.Nil(t, notice)
	case <-time.After(time.Second):
		t.Fatal("startApplyBrowser did not stop after parent cancellation")
	}
}
