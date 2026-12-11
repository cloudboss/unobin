package e2etest

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestShouldPinStack(t *testing.T) {
	pinned := map[string]bool{"stacks/pinned.ub": true}
	tests := []struct {
		name      string
		cmd       Command
		stackPath string
		want      bool
	}{
		{
			name:      "pins first stack command",
			cmd:       Command{Name: "validate", Args: []string{"validate", "-c", "stacks/dev.ub"}},
			stackPath: "stacks/dev.ub",
			want:      true,
		},
		{
			name:      "skips explicit pin command",
			cmd:       Command{Name: "pin", Args: []string{"pin", "-c", "stacks/dev.ub"}},
			stackPath: "stacks/dev.ub",
		},
		{
			name: "skips command opt out",
			cmd: Command{
				Name:    "validate",
				Args:    []string{"validate", "-c", "stacks/dev.ub"},
				SkipPin: true,
			},
			stackPath: "stacks/dev.ub",
		},
		{
			name:      "skips existing stack pin",
			cmd:       Command{Name: "validate", Args: []string{"validate", "-c", "stacks/pinned.ub"}},
			stackPath: "stacks/pinned.ub",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, shouldPinStack(tt.cmd, tt.stackPath, pinned))
		})
	}
}

func TestCheckCompiledDeterminism(t *testing.T) {
	caseDir := t.TempDir()
	counterFile := filepath.Join(t.TempDir(), "count")
	script := filepath.Join(t.TempDir(), "fake-bin")
	require.NoError(t, os.WriteFile(script, []byte(
		"#!/bin/sh\nif [ \"$1\" = \"stable\" ]; then echo ok; exit 0; fi\n"+
			"n=0; if [ -f \""+counterFile+"\" ]; then n=$(cat \""+counterFile+"\"); fi\n"+
			"n=$((n+1)); echo \"$n\" > \""+counterFile+"\"; echo \"run-$n\"\n",
	), 0o755))

	cfg := config{repoRoot: t.TempDir()}

	stableCase := CompiledCase{
		Name:          "stable",
		Dir:           caseDir,
		Build:         true,
		Deterministic: true,
		Commands:      []Command{{Name: "cmd", Args: []string{"stable"}}},
	}
	first, _, err := runCompiledCommands(t, cfg, stableCase, t.TempDir(), script, false)
	require.NoError(t, err)
	require.NoError(t, checkCompiledDeterminism(t, cfg, stableCase, script, first))

	flakyCase := CompiledCase{
		Name:          "flaky",
		Dir:           caseDir,
		Build:         true,
		Deterministic: true,
		Commands:      []Command{{Name: "cmd", Args: []string{"flaky"}}},
	}
	firstFlaky, _, err := runCompiledCommands(t, cfg, flakyCase, t.TempDir(), script, false)
	require.NoError(t, err)
	err = checkCompiledDeterminism(t, cfg, flakyCase, script, firstFlaky)
	require.Error(t, err)
	require.Contains(t, err.Error(), "stdout is not deterministic")
}

func TestStackPathFromArgsHandlesShortEqualsForm(t *testing.T) {
	got, ok := stackPathFromArgs([]string{"validate", "-c=stacks/dev.ub"})
	require.True(t, ok)
	require.Equal(t, "stacks/dev.ub", got)
}

func TestReplaceCaseFileWithRestoreRestoresOriginal(t *testing.T) {
	dir := t.TempDir()
	origPath := filepath.Join(dir, "target.txt")
	replPath := filepath.Join(dir, "replacement.txt")
	require.NoError(t, os.WriteFile(origPath, []byte("original\n"), 0o640))
	require.NoError(t, os.WriteFile(replPath, []byte("changed\n"), 0o644))

	restore, err := replaceCaseFileWithRestore(dir, "target.txt", "replacement.txt")
	require.NoError(t, err)
	got, err := os.ReadFile(origPath)
	require.NoError(t, err)
	require.Equal(t, "changed\n", string(got))

	require.NoError(t, restore())
	got, err = os.ReadFile(origPath)
	require.NoError(t, err)
	require.Equal(t, "original\n", string(got))
}
