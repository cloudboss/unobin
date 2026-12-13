package factorycli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/encrypters"
	"github.com/cloudboss/unobin/pkg/sdk/state"
	localstate "github.com/cloudboss/unobin/pkg/state/local"
)

func runFactoryCommand(info Info, args ...string) (string, string, error) {
	cmd := newRootCmd(info)
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return stdout.String(), stderr.String(), err
}

func setupCommandWorkspace(t *testing.T) (Info, string) {
	t.Helper()
	factory := ubtest.ReadValidFixture(t, "testdata/ub/plan-command", "factory")
	stackSource := ubtest.ReadValidFixture(t, "testdata/ub/plan-command", "stack")
	info := testInfo(t, factory)
	info.FactoryName = "demo"
	stackPath := filepath.Join("stacks", "dev.ub")
	require.NoError(t, os.MkdirAll(filepath.Dir(stackPath), 0o755))
	require.NoError(t, os.WriteFile(stackPath, []byte(stackSource), 0o644))
	return info, stackPath
}

func writeTestSnapshot(t *testing.T, info Info, stack string, snap *state.Snapshot) string {
	t.Helper()
	store, err := localstate.NewStore(".state", info.FactoryName, stack, encrypters.Noop{})
	require.NoError(t, err)
	rev, err := store.Write(t.Context(), snap)
	require.NoError(t, err)
	require.NoError(t, store.SetCurrent(t.Context(), rev))
	return rev
}

func TestPrintGraphAndSchemaCommands(t *testing.T) {
	info, _ := setupCommandWorkspace(t)

	for _, format := range []string{"text", "dot", "json", "unobin"} {
		t.Run("print-graph-"+format, func(t *testing.T) {
			out, _, err := runFactoryCommand(info, "print-graph", "--format", format)
			require.NoError(t, err)
			assert.Contains(t, out, "action.greeting")
			if format == "json" {
				var doc map[string]any
				require.NoError(t, json.Unmarshal([]byte(out), &doc))
				assert.Equal(t, "graph", doc["kind"])
			}
		})
	}

	_, _, err := runFactoryCommand(info, "print-graph", "--format", "bogus")
	require.Error(t, err)

	out, _, err := runFactoryCommand(info, "schema", "show", "--format", "json")
	require.NoError(t, err)
	var schemaDoc map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &schemaDoc))
	assert.Equal(t, "schema", schemaDoc["kind"])

	tmplOut, _, err := runFactoryCommand(info, "schema", "template")
	require.NoError(t, err)
	assert.Contains(t, tmplOut, "stack:")
	assert.Contains(t, tmplOut, "message:")

	tmplFile := filepath.Join(t.TempDir(), "starter.ub")
	_, _, err = runFactoryCommand(info, "schema", "template", "-o", tmplFile)
	require.NoError(t, err)
	written, err := os.ReadFile(tmplFile)
	require.NoError(t, err)
	assert.Contains(t, string(written), "stack:")
}

func TestPlanApplyRefreshAndOutputCommands(t *testing.T) {
	info, stackPath := setupCommandWorkspace(t)

	_, _, err := runFactoryCommand(info, "pin", "-c", stackPath)
	require.NoError(t, err)

	planPath := filepath.Join(t.TempDir(), "dev.ubp")
	_, _, err = runFactoryCommand(info, "plan", "-c", stackPath, "-o", planPath)
	require.NoError(t, err)

	// Text apply succeeds with --allow-unencrypted-plan for noop plan.
	applyOut, applyErrOut, err := runFactoryCommand(
		info, "apply", "--allow-unencrypted-plan", planPath,
	)
	require.NoError(t, err)
	assert.Contains(t, applyOut+applyErrOut, "action.greeting")

	// Machine JSON stream apply emits valid JSON lines.
	planPath2 := filepath.Join(t.TempDir(), "dev2.ubp")
	_, _, err = runFactoryCommand(info, "plan", "-c", stackPath, "-o", planPath2)
	require.NoError(t, err)
	streamOut, _, err := runFactoryCommand(
		info, "apply", "--allow-unencrypted-plan", "--format", "json", planPath2,
	)
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(streamOut), "\n")
	require.NotEmpty(t, lines)
	for _, line := range lines {
		var rec map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &rec))
		assert.NotEmpty(t, rec["kind"])
	}

	// Tampered plan payload is rejected.
	tampered := filepath.Join(t.TempDir(), "tampered.ubp")
	rawPlan, err := os.ReadFile(planPath2)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(tampered, append(rawPlan, 'x'), 0o600))
	_, _, err = runFactoryCommand(info, "apply", "--allow-unencrypted-plan", tampered)
	require.Error(t, err)

	// Refresh works in text and JSON formats.
	refreshText, _, err := runFactoryCommand(info, "refresh", "-c", stackPath)
	require.NoError(t, err)
	assert.Contains(t, refreshText, "Refreshed")

	refreshJSON, _, err := runFactoryCommand(
		info, "refresh", "-c", stackPath, "--format", "json",
	)
	require.NoError(t, err)
	var refreshDoc map[string]any
	require.NoError(t, json.Unmarshal([]byte(refreshJSON), &refreshDoc))
	assert.Equal(t, "refresh-result", refreshDoc["kind"])
	assert.Equal(t, true, refreshDoc["ok"])

	// Seed snapshot outputs and verify output command in text and JSON.
	writeTestSnapshot(t, info, "dev", &state.Snapshot{
		FormatVersion: state.CurrentFormatVersion,
		Factory:       state.FactoryInfo{Name: info.FactoryName},
		Stack:         "dev",
		Outputs:       map[string]any{"greeting": "hi", "count": int64(3)},
	})

	allText, _, err := runFactoryCommand(info, "output", "-c", stackPath)
	require.NoError(t, err)
	assert.Contains(t, allText, "greeting:")
	assert.Contains(t, allText, "count: 3")

	singleText, _, err := runFactoryCommand(info, "output", "-c", stackPath, "greeting")
	require.NoError(t, err)
	assert.Contains(t, singleText, "hi")

	allJSON, _, err := runFactoryCommand(
		info, "output", "-c", stackPath, "--format", "json",
	)
	require.NoError(t, err)
	var outputsDoc map[string]any
	require.NoError(t, json.Unmarshal([]byte(allJSON), &outputsDoc))
	assert.Equal(t, "outputs", outputsDoc["kind"])

	singleJSON, _, err := runFactoryCommand(
		info, "output", "-c", stackPath, "--format", "json", "greeting",
	)
	require.NoError(t, err)
	var oneDoc map[string]any
	require.NoError(t, json.Unmarshal([]byte(singleJSON), &oneDoc))
	assert.Equal(t, "output", oneDoc["kind"])
	assert.Equal(t, "hi", oneDoc["value"])

	_, _, err = runFactoryCommand(info, "output", "-c", stackPath, "missing")
	require.Error(t, err)
}

func TestStateSubcommands(t *testing.T) {
	info, stackPath := setupCommandWorkspace(t)

	snap1 := &state.Snapshot{
		FormatVersion: state.CurrentFormatVersion,
		Factory:       state.FactoryInfo{Name: info.FactoryName},
		Stack:         "dev",
		Entries: []*state.Entry{
			{
				Address:  "action.old",
				Category: "action",
				Binding:  &state.Binding{Alias: "core", Export: "echo"},
				Inputs:   map[string]any{"echo": "alpha"},
				Outputs:  map[string]any{"echo": "alpha"},
			},
		},
	}
	writeTestSnapshot(t, info, "dev", snap1)
	writeTestSnapshot(t, info, "dev", snap1)

	// state list (text & json)
	listText, _, err := runFactoryCommand(info, "state", "list", "-c", stackPath)
	require.NoError(t, err)
	assert.Contains(t, listText, "action.old")

	listJSON, _, err := runFactoryCommand(
		info, "state", "list", "-c", stackPath, "--format", "json",
	)
	require.NoError(t, err)
	var listDoc map[string]any
	require.NoError(t, json.Unmarshal([]byte(listJSON), &listDoc))
	assert.Equal(t, "state-list", listDoc["kind"])

	// state show (text, json, and missing)
	showText, _, err := runFactoryCommand(
		info, "state", "show", "-c", stackPath, "action.old",
	)
	require.NoError(t, err)
	assert.Contains(t, showText, "action.old")
	assert.Contains(t, showText, "alpha")

	showJSON, _, err := runFactoryCommand(
		info, "state", "show", "-c", stackPath, "--format", "json", "action.old",
	)
	require.NoError(t, err)
	var showDoc map[string]any
	require.NoError(t, json.Unmarshal([]byte(showJSON), &showDoc))
	assert.Equal(t, "state-entry", showDoc["kind"])

	_, _, err = runFactoryCommand(
		info, "state", "show", "-c", stackPath, "action.missing",
	)
	require.Error(t, err)

	// state pull
	pullOut, _, err := runFactoryCommand(info, "state", "pull", "-c", stackPath)
	require.NoError(t, err)
	var pulled state.Snapshot
	require.NoError(t, json.Unmarshal([]byte(pullOut), &pulled))
	require.Len(t, pulled.Entries, 1)

	// state snapshots list & gc (text & json)
	snapsOut, _, err := runFactoryCommand(
		info, "state", "snapshots", "list", "-c", stackPath, "--format", "json",
	)
	require.NoError(t, err)
	var snapsDoc map[string]any
	require.NoError(t, json.Unmarshal([]byte(snapsOut), &snapsDoc))
	assert.Equal(t, "state-snapshots", snapsDoc["kind"])

	gcOut, _, err := runFactoryCommand(
		info, "state", "snapshots", "gc", "-c", stackPath, "--keep", "0", "--format", "json",
	)
	require.NoError(t, err)
	var gcDoc map[string]any
	require.NoError(t, json.Unmarshal([]byte(gcOut), &gcDoc))
	assert.Equal(t, "state-gc-result", gcDoc["kind"])
	assert.Equal(t, true, gcDoc["ok"])

	// state move & remove (text & json)
	moveOut, _, err := runFactoryCommand(
		info, "state", "move", "-c", stackPath, "--format", "json",
		"action.old", "action.greeting",
	)
	require.NoError(t, err)
	var moveDoc map[string]any
	require.NoError(t, json.Unmarshal([]byte(moveOut), &moveDoc))
	assert.Equal(t, "state-move-result", moveDoc["kind"])
	assert.Equal(t, true, moveDoc["ok"])

	rmOut, _, err := runFactoryCommand(
		info, "state", "remove", "-c", stackPath, "--format", "json", "action.greeting",
	)
	require.NoError(t, err)
	var rmDoc map[string]any
	require.NoError(t, json.Unmarshal([]byte(rmOut), &rmDoc))
	assert.Equal(t, "state-remove-result", rmDoc["kind"])
	assert.Equal(t, true, rmDoc["ok"])

	// state force-unlock
	unlockOut, _, err := runFactoryCommand(
		info, "state", "force-unlock", "-c", stackPath, "--format", "json",
	)
	require.NoError(t, err)
	var unlockDoc map[string]any
	require.NoError(t, json.Unmarshal([]byte(unlockOut), &unlockDoc))
	assert.Equal(t, "state-force-unlock-result", unlockDoc["kind"])
}
