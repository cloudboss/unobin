package factorycli

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/encrypters"
	"github.com/cloudboss/unobin/pkg/runtime"
	sdkencrypt "github.com/cloudboss/unobin/pkg/sdk/encrypt"
)

type applyFormatGolden struct {
	Cases []applyFormatCaseGolden `json:"cases"`
}

type applyFormatCaseGolden struct {
	Name       string `json:"name"`
	Format     string `json:"format"`
	Deprecated bool   `json:"deprecated"`
	Conflict   string `json:"conflict"`
	Error      string `json:"error"`
}

func TestApplyFormatPrecedenceGolden(t *testing.T) {
	cases := []struct {
		name   string
		format *string
		output *string
	}{
		{name: "defaults to text"},
		{name: "explicit format", format: new("json")},
		{name: "deprecated output", output: new("unobin")},
		{
			name: "both flags conflict", format: new("json"),
			output: new("unobin"),
		},
		{
			name: "invalid format wins", format: new("yaml"),
			output: new("bogus"),
		},
		{
			name: "invalid output follows valid format", format: new("json"),
			output: new("bogus"),
		},
		{name: "invalid output", output: new("bogus")},
		{
			name: "text format conflict", format: new("text"),
			output: new("json"),
		},
	}
	result := applyFormatGolden{}
	for _, tc := range cases {
		command := newApplyCmd(Info{})
		if tc.format != nil {
			require.NoError(t, command.Flags().Set("format", *tc.format))
		}
		if tc.output != nil {
			require.NoError(t, command.Flags().Set("output", *tc.output))
		}
		output, err := command.Flags().GetString("output")
		require.NoError(t, err)
		format, deprecated, conflict, err := resolveApplyCommandFormat(command, output)
		entry := applyFormatCaseGolden{
			Name: tc.name, Format: string(format), Deprecated: deprecated,
			Conflict: runnerErrorString(conflict), Error: runnerErrorString(err),
		}
		result.Cases = append(result.Cases, entry)
	}
	got, err := json.MarshalIndent(result, "", "  ")
	require.NoError(t, err)
	got = append(got, '\n')
	want, err := os.ReadFile("testdata/apply-format-precedence.json")
	require.NoError(t, err)
	require.Equal(t, string(want), string(got))
}

func TestApplyRejectsNoopPlanByDefault(t *testing.T) {
	factory := ubtest.ReadValidFixture(t, "testdata/ub/assets-runner", "empty-factory")
	info := testInfo(t, factory)
	stateDir := filepath.Join(t.TempDir(), "state")

	writePlan := func(t *testing.T, name string, enc sdkencrypt.Encrypter) string {
		t.Helper()
		plan := &runtime.Plan{
			Stack: "dev",
			Backend: &runtime.StateRef{
				Name: "local",
				Body: map[string]any{"path": stateDir},
			},
		}
		sealed, err := runtime.SealPlan(plan, enc)
		require.NoError(t, err)
		planPath := filepath.Join(t.TempDir(), name)
		require.NoError(t, os.WriteFile(planPath, sealed, 0o600))
		return planPath
	}

	noopPlan := writePlan(t, "noop.ubp", encrypters.Noop{})

	_, failure := prepareApplyCommand(info, noopPlan, 0, false)
	require.NotNil(t, failure)
	require.Contains(t, failure.Error(), "--allow-unencrypted-plan")

	var rawEnv map[string]any
	noopBytes, err := os.ReadFile(noopPlan)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(noopBytes, &rawEnv))
	delete(rawEnv, "encrypter")
	noRefBytes, err := json.Marshal(rawEnv)
	require.NoError(t, err)
	noRefPlan := filepath.Join(t.TempDir(), "no-ref.ubp")
	require.NoError(t, os.WriteFile(noRefPlan, noRefBytes, 0o600))
	t.Setenv("UB_STATE_KEY", "")
	_, failure = prepareApplyCommand(info, noRefPlan, 0, false)
	require.NotNil(t, failure)
	require.Contains(t, failure.Error(), "--allow-unencrypted-plan")

	prepared, failure := prepareApplyCommand(info, noopPlan, 0, true)
	require.Nil(t, failure)
	require.NotNil(t, prepared)

	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	t.Setenv("UB_TEST_APPLY_KEY", key)
	envEnc, err := encrypters.NewEnvKey("UB_TEST_APPLY_KEY")
	require.NoError(t, err)
	envPlan := writePlan(t, "env.ubp", envEnc)

	prepared, failure = prepareApplyCommand(info, envPlan, 0, false)
	require.Nil(t, failure)
	require.NotNil(t, prepared)
}

func TestApplyTextLockedWriterSerializesConcurrentOutput(t *testing.T) {
	var buf bytes.Buffer
	stderr := &lockedWriter{w: &buf}
	require.False(t, isTerminal(stderr))

	signals := make(chan os.Signal, 1)
	controller := newApplySignalController(
		context.Background(), signals, time.Hour, time.After,
	)
	noticesDone := forwardApplyTextNotices(stderr, controller)

	events := make(chan runtime.ApplyEvent, 16)
	renderDone := make(chan struct{})
	go func() {
		defer close(renderDone)
		consumeApplyEvents(events, stderr, FormatText)
	}()

	signals <- syscall.SIGINT
	for range 10 {
		events <- runtime.ApplyEvent{
			Address:  "resource.item",
			Kind:     runtime.NodeResource,
			Decision: runtime.DecisionCreate,
			Stage:    runtime.StageStart,
		}
		events <- runtime.ApplyEvent{
			Address:  "resource.item",
			Kind:     runtime.NodeResource,
			Decision: runtime.DecisionCreate,
			Stage:    runtime.StageDone,
		}
	}
	close(events)
	<-renderDone
	<-controller.Drain()
	controller.Stop()
	<-noticesDone

	require.Contains(t, buf.String(), applyDrainMessage)
	require.Contains(t, buf.String(), "resource.item")
}
