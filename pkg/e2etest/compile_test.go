package e2etest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/encrypters"
	"github.com/cloudboss/unobin/pkg/program"
	"github.com/cloudboss/unobin/pkg/runtime"
	sdkstate "github.com/cloudboss/unobin/pkg/sdk/state"
	"github.com/cloudboss/unobin/pkg/state/local"
)

func TestCompileCaseBuildsBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("skipped: spawns go build")
	}
	cases, err := DiscoverCompiledCases(compiledFixtureDir(t))
	require.NoError(t, err)
	require.Len(t, cases, 1)
	c := cases[0]

	repoRoot := e2eRepoRoot(t)
	workspace := copyCaseToWorkspace(t, c.Dir)
	cfg, err := newConfig(t.Context(), []Option{
		WithUnobinDir(repoRoot),
		WithBuildProfile(program.BuildProfileLocal),
		WithGoModule("example.com/unobin/e2elib", e2eLibraryDir(t)),
	})
	require.NoError(t, err)
	binary, err := compileCase(cfg, c, workspace)
	require.NoError(t, err)
	require.FileExists(t, binary)

	cmd := c.Commands[0]
	got, err := runCommand(t.Context(), workspace, binary, cmd)
	require.NoError(t, err)
	got = normalizeCommandResult(got, repoRoot)
	require.NoError(t, compareCommandGoldens(c.Dir, cmd, got, updateEnabled()))
}

func compiledFixtureDir(t *testing.T) string {
	t.Helper()
	return filepath.Join(e2eRepoRoot(t), "pkg", "e2etest", "testdata", "ub", "valid", "compiled")
}

func TestLifecycleAcrossIndependentBuilds(t *testing.T) {
	root := e2eRepoRoot(t)
	dir := filepath.Join(root, "tests", "e2e", "testdata", "compiled-cases", "lifecycle")
	cases, err := DiscoverCompiledCases(dir)
	require.NoError(t, err)
	require.Len(t, cases, 1)
	c := cases[0]
	c.Deterministic = false
	if updateEnabled() {
		c.Dir = copyCaseToWorkspace(t, c.Dir)
	}
	cfg, err := newConfig(t.Context(), []Option{
		WithUnobinDir(root),
		WithBuildProfile(program.BuildProfileLocal),
		WithGoModule("example.com/unobin/e2elib", e2eLibraryDir(t)),
	})
	require.NoError(t, err)

	first := runCompiledCase(t, cfg, c)
	second := runCompiledCase(t, cfg, c)
	require.NotEqual(t, first, second)
	revision, artifacts := lifecycleArtifacts(t, first)
	otherRevision, other := lifecycleArtifacts(t, second)
	require.Regexp(t, "^[0-9a-f]{12}$", revision)
	require.Equal(t, revision, otherRevision)
	require.Equal(t, artifacts, other)

	require.NoError(t, compareTextGolden(
		"testdata/lifecycle-artifacts.json", artifacts, updateEnabled()))
}

func lifecycleArtifacts(t *testing.T, workspace string) (string, string) {
	t.Helper()
	store, err := local.NewStore(filepath.Join(workspace, ".unobin", "state"),
		"lifecycle", "dev", encrypters.Noop{})
	require.NoError(t, err)
	current, err := store.Current(t.Context())
	require.NoError(t, err)
	revision := current.Factory.ContentRevision
	artifacts := make(map[string]json.RawMessage)
	plans := []string{"create.ubp", "noop.ubp", "update.ubp", "replace.ubp", "destroy.ubp"}
	for _, name := range plans {
		body, err := os.ReadFile(filepath.Join(workspace, name))
		require.NoError(t, err)
		plan, err := runtime.OpenPlan(t.Context(), body, planSummaryEncrypter)
		require.NoError(t, err)
		require.Equal(t, revision, plan.Factory.ContentRevision, name)
		normalized, err := fullPlanJSON(plan)
		require.NoError(t, err)
		artifacts[name] = json.RawMessage(normalized)
	}
	revs, err := store.List(t.Context())
	require.NoError(t, err)
	for i, rev := range revs {
		snapshot, err := store.Get(t.Context(), rev)
		require.NoError(t, err)
		require.Equal(t, revision, snapshot.Factory.ContentRevision, rev)
		body, err := sdkstate.EncodeSnapshot(snapshot)
		require.NoError(t, err)
		normalized, err := normalizeStateSnapshot(string(body))
		require.NoError(t, err)
		artifacts[fmt.Sprintf("snapshot-%d", i+1)] = json.RawMessage(normalized)
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	require.NoError(t, enc.Encode(artifacts))
	return revision, out.String()
}
