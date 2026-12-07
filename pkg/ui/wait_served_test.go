package ui

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWaitServedContextReturnsOnCancel(t *testing.T) {
	srv, err := Start(Config{Factory: "demo", Stack: "dev"})
	require.NoError(t, err)
	defer srv.Close()

	srv.Complete(false, "interrupted")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	start := time.Now()
	served := srv.WaitServedContext(ctx, 10*time.Second)
	assert.False(t, served)
	assert.Less(t, time.Since(start), time.Second)
}
