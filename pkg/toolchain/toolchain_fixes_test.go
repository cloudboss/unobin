package toolchain

import (
	"context"
	"testing"

	"github.com/cloudboss/cachedeps"
	"github.com/stretchr/testify/require"
)

func TestLockCacheDependencyContextCancelsWhenHeld(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	cache := cachedeps.New("unobin-test")

	unlock, err := lockCacheDependencyContext(context.Background(), cache, Go)
	require.NoError(t, err)
	defer unlock()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = lockCacheDependencyContext(ctx, cache, Go)
	require.ErrorIs(t, err, context.Canceled)
}
