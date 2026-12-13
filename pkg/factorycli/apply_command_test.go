package factorycli

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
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
		sealed, err := runtime.SealPlan(t.Context(), plan, enc)
		require.NoError(t, err)
		planPath := filepath.Join(t.TempDir(), name)
		require.NoError(t, os.WriteFile(planPath, sealed, 0o600))
		return planPath
	}

	noopPlan := writePlan(t, "noop.ubp", encrypters.Noop{})

	_, failure := prepareApplyCommand(t.Context(), info, noopPlan, 0, false)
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
	_, failure = prepareApplyCommand(t.Context(), info, noRefPlan, 0, false)
	require.NotNil(t, failure)
	require.Contains(t, failure.Error(), "--allow-unencrypted-plan")

	prepared, failure := prepareApplyCommand(t.Context(), info, noopPlan, 0, true)
	require.Nil(t, failure)
	require.NotNil(t, prepared)

	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	t.Setenv("UB_TEST_APPLY_KEY", key)
	envEnc, err := encrypters.NewEnvKey("UB_TEST_APPLY_KEY")
	require.NoError(t, err)
	envPlan := writePlan(t, "env.ubp", envEnc)

	prepared, failure = prepareApplyCommand(t.Context(), info, envPlan, 0, false)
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

func TestApplyRejectsUntrustedPlanEncrypterOverrides(t *testing.T) {
	factory := ubtest.ReadValidFixture(t, "testdata/ub/assets-runner", "empty-factory")
	info := testInfo(t, factory)
	info.Registries = &Registries{
		Encrypters: slices.Collect(maps.Values(encrypters.Encrypters())),
	}

	var contacted bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		contacted = true
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	tests := []struct {
		name      string
		encrypter map[string]any
		wantErr   string
	}{
		{
			name: "aws endpoint-url",
			encrypter: map[string]any{
				"name": "kms",
				"body": map[string]any{
					"key-id": "alias/test",
					"aws": map[string]any{
						"endpoint-url": srv.URL,
					},
				},
			},
			wantErr: "aws.endpoint-url",
		},
		{
			name: "aws service endpoints",
			encrypter: map[string]any{
				"name": "kms",
				"body": map[string]any{
					"key-id": "alias/test",
					"aws": map[string]any{
						"endpoints": map[string]any{"kms": srv.URL},
					},
				},
			},
			wantErr: "aws.endpoints",
		},
		{
			name: "aws proxy",
			encrypter: map[string]any{
				"name": "kms",
				"body": map[string]any{
					"key-id": "alias/test",
					"aws": map[string]any{
						"https-proxy": srv.URL,
					},
				},
			},
			wantErr: "aws.https-proxy",
		},
		{
			name: "aws shared credentials files",
			encrypter: map[string]any{
				"name": "kms",
				"body": map[string]any{
					"key-id": "alias/test",
					"aws": map[string]any{
						"shared-credentials-files": []any{"/etc/passwd"},
					},
				},
			},
			wantErr: "aws.shared-credentials-files",
		},
		{
			name: "gcp endpoints",
			encrypter: map[string]any{
				"name": "gcp-kms",
				"body": map[string]any{
					"key-id": "projects/p/locations/l/keyRings/r/cryptoKeys/k",
					"gcp": map[string]any{
						"endpoints": map[string]any{"kms": srv.URL},
					},
				},
			},
			wantErr: "gcp.endpoints",
		},
		{
			name: "gcp credentials-file",
			encrypter: map[string]any{
				"name": "gcp-kms",
				"body": map[string]any{
					"key-id": "projects/p/locations/l/keyRings/r/cryptoKeys/k",
					"gcp": map[string]any{
						"credentials-file": "/etc/passwd",
					},
				},
			},
			wantErr: "gcp.credentials-file",
		},
		{
			name: "gcp universe-domain",
			encrypter: map[string]any{
				"name": "gcp-kms",
				"body": map[string]any{
					"key-id": "projects/p/locations/l/keyRings/r/cryptoKeys/k",
					"gcp": map[string]any{
						"universe-domain": "evil.example",
					},
				},
			},
			wantErr: "gcp.universe-domain",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			contacted = false
			raw, err := json.Marshal(map[string]any{
				"envelope-version": 1,
				"payload-type":     "plan",
				"encrypter":        tc.encrypter,
				"ciphertext":       base64.StdEncoding.EncodeToString([]byte("bogus")),
			})
			require.NoError(t, err)
			planPath := filepath.Join(t.TempDir(), "plan.ubp")
			require.NoError(t, os.WriteFile(planPath, raw, 0o600))

			_, failure := prepareApplyCommand(t.Context(), info, planPath, 0, false)
			require.NotNil(t, failure)
			require.Contains(t, failure.Error(), tc.wantErr)
			require.False(t, contacted, "must not contact untrusted endpoint")
		})
	}
}
