package e2etest

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runCompiledCase(t *testing.T, cfg config, c CompiledCase) {
	t.Helper()
	if testing.Short() && c.Build {
		t.Skip("skipped: spawns go build")
	}
	workspace := copyCaseToWorkspace(t, c.Dir)
	logProgress(t, "%s: fixture copied", c.Name)
	if err := prepareEmptyDirectories(workspace, c.EmptyDirectories); err != nil {
		t.Fatal(err)
	}
	logProgress(t, "%s: compile start", c.Name)
	binary, err := compileCase(cfg, c, workspace)
	if err != nil {
		t.Fatal(err)
	}
	logProgress(t, "%s: compile done", c.Name)
	if c.Build {
		if _, err := os.Stat(binary); err != nil {
			t.Fatalf("built binary: %v", err)
		}
	}
	if err := checkAssetBundle(workspace, c.AssetBundle); err != nil {
		t.Fatal(err)
	}
	if err := checkAssetIdentity(
		cfg,
		c,
		workspace,
		c.AssetIdentity,
	); err != nil {
		t.Fatal(err)
	}
	if err := removeCasePaths(workspace, c.RemoveAfterCompile); err != nil {
		t.Fatal(err)
	}
	if err := seedState(workspace, c); err != nil {
		t.Fatal(err)
	}
	if err := createStateLocks(workspace, c); err != nil {
		t.Fatal(err)
	}
	logProgress(t, "%s: state prepared", c.Name)
	pinned := map[string]bool{}
	var lastStackPath string
	for _, cmd := range c.Commands {
		cmd = cfg.command(cmd)
		if stackPath, ok := stackPathFromArgs(cmd.Args); ok {
			lastStackPath = stackPath
			if shouldPinStack(cmd, stackPath, pinned) {
				logProgress(t, "%s: pin %s start", c.Name, stackPath)
				pinStack(t, workspace, binary, stackPath, cfg)
				pinned[stackPath] = true
				logProgress(t, "%s: pin %s done", c.Name, stackPath)
			}
		}
		if err := tamperPlanFiles(workspace, cmd.TamperPlanFiles); err != nil {
			t.Fatal(err)
		}
		logProgress(t, "%s: command %s start: %s", c.Name, cmd.Name, strings.Join(cmd.Args, " "))
		got, err := runCommand(t.Context(), workspace, binary, cmd)
		if err != nil {
			t.Fatalf("%s: %v", cmd.Name, err)
		}
		logProgress(t, "%s: command %s done: exit %d", c.Name, cmd.Name, got.ExitCode)
		got, err = normalizeCaseCommandResult(got, cmd, cfg.repoRoot, workspace)
		if err != nil {
			t.Fatalf("%s: normalize output: %v", cmd.Name, err)
		}
		if err := compareCommandGoldens(c.Dir, cmd, got, updateEnabled()); err != nil {
			t.Fatal(err)
		}
	}
	if err := checkAssetCache(workspace, c.AssetCache); err != nil {
		t.Fatal(err)
	}
	if len(c.Files) > 0 {
		logProgress(t, "%s: file checks start", c.Name)
		files, err := readFileResults(workspace, c.Files)
		if err != nil {
			t.Fatal(err)
		}
		files, err = normalizeCaseFileResults(files, c.Files, cfg.repoRoot, workspace)
		if err != nil {
			t.Fatal(err)
		}
		if err := compareFileGoldens(c.Dir, c.Files, files, updateEnabled()); err != nil {
			t.Fatal(err)
		}
		logProgress(t, "%s: file checks done", c.Name)
	}
	if err := checkFileExclusions(workspace, c.FileExclusions); err != nil {
		t.Fatal(err)
	}
	if err := comparePlanSummaries(c.Dir, workspace, c.PlanSummaries, updateEnabled()); err != nil {
		t.Fatal(err)
	}
	if err := comparePlanEnvelopes(c.Dir, workspace, c.PlanEnvelopes, updateEnabled()); err != nil {
		t.Fatal(err)
	}
	if err := compareStateEnvelopes(c.Dir, workspace, c, updateEnabled()); err != nil {
		t.Fatal(err)
	}
	if err := checkAbsentFiles(workspace, c.AbsentFiles); err != nil {
		t.Fatal(err)
	}
	if c.StateSummary != "" {
		if lastStackPath == "" {
			t.Fatal("state summary requires a command with -c or --config")
		}
		if err := compareStateSummary(c.Dir, workspace, c, lastStackPath, updateEnabled()); err != nil {
			t.Fatal(err)
		}
	}
}

func pinStack(t *testing.T, workspace, binary, stackPath string, cfg config) {
	t.Helper()
	cmd := Command{
		Name: "pin",
		Args: []string{"pin", "-c", stackPath},
	}
	got, err := runCommand(t.Context(), workspace, binary, cfg.command(cmd))
	if err != nil {
		t.Fatalf("pin %s: %v", stackPath, err)
	}
	if got.ExitCode != 0 {
		t.Fatalf(
			"pin %s failed with exit code %d\nstdout:\n%s\nstderr:\n%s",
			stackPath,
			got.ExitCode,
			got.Stdout,
			got.Stderr,
		)
	}
}

func stackPathFromArgs(args []string) (string, bool) {
	for i, arg := range args {
		switch {
		case arg == "-c" || arg == "--config":
			if i+1 < len(args) {
				return args[i+1], true
			}
		case strings.HasPrefix(arg, "--config="):
			return strings.TrimPrefix(arg, "--config="), true
		}
	}
	return "", false
}

func shouldPinStack(cmd Command, stackPath string, pinned map[string]bool) bool {
	return stackPath != "" && !cmd.SkipPin && !isPinCommand(cmd) && !pinned[stackPath]
}

func isPinCommand(cmd Command) bool {
	return len(cmd.Args) > 0 && cmd.Args[0] == "pin"
}

func readFileResults(workspace string, checks []FileCheck) (map[string]string, error) {
	out := make(map[string]string, len(checks))
	for _, check := range checks {
		path := filepath.Join(workspace, filepath.FromSlash(check.Path))
		body, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", check.Path, err)
		}
		out[check.Path] = string(body)
	}
	return out, nil
}
