package ui

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/runtime"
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

func TestCompleteExcludesOutputStepsFromTotals(t *testing.T) {
	srv, err := Start(Config{
		Factory: "demo",
		Stack:   "dev",
		Graph: []runtime.StepNode{
			{Address: "resource.a", Kind: runtime.NodeResource, Decision: runtime.DecisionCreate},
			{Address: "output.url", Kind: runtime.NodeOutput, Decision: runtime.DecisionEval},
		},
	})
	require.NoError(t, err)
	defer srv.Close()

	srv.Observe(runtime.ApplyEvent{
		Address:  "resource.a",
		Decision: runtime.DecisionCreate,
		Stage:    runtime.StageDone,
	})
	srv.Observe(runtime.ApplyEvent{
		Address:  "output.url",
		Decision: runtime.DecisionEval,
		Stage:    runtime.StageDone,
	})
	srv.Complete(true, "")

	require.NotNil(t, srv.result)
	assert.Equal(t, 1, srv.result.Succeeded)
	assert.Equal(t, 0, srv.result.Failed)
	assert.Equal(t, 0, srv.result.NotRun)
}

func TestSplitBrowserCommandHandlesArgsAndQuotes(t *testing.T) {
	assert.Equal(t, []string{"google-chrome", "--new-window"},
		splitBrowserCommand("google-chrome --new-window"))
	assert.Equal(t, []string{"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome", "--app"},
		splitBrowserCommand(`"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" --app`))
	assert.Nil(t, splitBrowserCommand("   "))
}

func TestAppJSClearsIntervalAndPreservesStartTime(t *testing.T) {
	script, err := assetsFS.ReadFile("assets/app.js")
	require.NoError(t, err)
	text := string(script)
	assert.Contains(t, text, "clearInterval(state.timer)")
	assert.Contains(t, text, "if (!state.runStartedAt) state.runStartedAt = Date.now()")
}
