package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/compile"
	"github.com/cloudboss/unobin/pkg/encrypters"
	"github.com/cloudboss/unobin/pkg/program"
	"github.com/cloudboss/unobin/pkg/runtime"
	"github.com/cloudboss/unobin/pkg/sdk/encrypt"
	"github.com/cloudboss/unobin/pkg/sdk/state"
	"github.com/cloudboss/unobin/pkg/state/local"
)

type persistedEvent struct {
	Op       string `json:"op"`
	Kind     string `json:"kind"`
	Name     string `json:"name"`
	Region   string `json:"region"`
	HasToken bool   `json:"has-token"`
	TokenSeq string `json:"token-seq"`
}

func buildPersistenceFactory(t *testing.T, name, factoryDir string) string {
	t.Helper()
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	require.NoError(t, err)
	persistMod, err := filepath.Abs(filepath.Join("testdata", "modules", "persistlib"))
	require.NoError(t, err)
	outDir := filepath.Join(t.TempDir(), name)
	var stdout, stderr bytes.Buffer
	err = compile.Run(compile.Options{
		FactoryPath:      factoryDir,
		OutDir:           outDir,
		StackName:        name,
		LibraryPath:      "example.com/unobin/e2e/" + name,
		GoVersion:        compile.GoMajorMinor(),
		Version:          "v0.0.0",
		CLIVersion:       "dev",
		ReplaceUnobin:    repoRoot,
		ReplaceGoModules: map[string]string{"example.com/unobin/persistlib": persistMod},
		BuildProfile:     program.BuildProfileLocal,
		Build:            true,
		Stdout:           &stdout,
		Stderr:           &stderr,
	})
	require.NoError(t, err, "compile %s\nstdout:\n%s\nstderr:\n%s",
		name, stdout.String(), stderr.String())
	return filepath.Join(outDir, name)
}

func runFactoryCLI(
	t *testing.T, workDir, bin string, args ...string,
) (string, string, error) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), bin, args...)
	cmd.Dir = workDir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

func mustRunFactoryCLI(t *testing.T, workDir, bin string, args ...string) string {
	t.Helper()
	stdout, stderr, err := runFactoryCLI(t, workDir, bin, args...)
	require.NoError(t, err, "run %v\nstdout:\n%s\nstderr:\n%s", args, stdout, stderr)
	return stdout
}

func copyStackFile(t *testing.T, src, dst string) string {
	t.Helper()
	raw, err := os.ReadFile(src)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(dst), 0o755))
	require.NoError(t, os.WriteFile(dst, raw, 0o600))
	return dst
}

func openPlanNoop(t *testing.T, path string) (*runtime.PlanFile, string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	pf, err := runtime.OpenPlan(
		t.Context(), raw,
		func(context.Context, *runtime.StateRef) (encrypt.Encrypter, error) {
			return encrypters.Noop{}, nil
		},
	)
	require.NoError(t, err)
	encoded, err := json.Marshal(pf)
	require.NoError(t, err)
	return pf, string(encoded)
}

func pullStateSnapshot(t *testing.T, workDir, bin, stackPath string) (*state.Snapshot, string) {
	t.Helper()
	stdout := mustRunFactoryCLI(t, workDir, bin, "state", "pull", "-c", stackPath)
	snap, err := state.DecodeSnapshot([]byte(stdout))
	require.NoError(t, err)
	return snap, stdout
}

func readPersistedEvents(t *testing.T, workDir string) []persistedEvent {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(workDir, "events.ndjson"))
	require.NoError(t, err)
	var out []persistedEvent
	for line := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		var ev persistedEvent
		require.NoError(t, json.Unmarshal([]byte(line), &ev))
		out = append(out, ev)
	}
	return out
}

func TestPersistenceCompiledLifecycles(t *testing.T) {
	if testing.Short() {
		t.Skip("skipped: spawns go build")
	}
	fixtureRoot := filepath.Join("testdata", "ub", "valid", "persistence")

	basicBin := buildPersistenceFactory(t, "persist-basic", filepath.Join(fixtureRoot, "basic"))

	t.Run("plan apply refresh update destroy and format-3 artifacts", func(t *testing.T) {
		workDir := t.TempDir()
		createStack := copyStackFile(
			t, filepath.Join(fixtureRoot, "basic", "stack-create.ub"),
			filepath.Join(workDir, "stacks", "dev.ub"),
		)
		mustRunFactoryCLI(t, workDir, basicBin, "pin", "-c", createStack)

		// Plan in fresh process.
		mustRunFactoryCLI(t, workDir, basicBin,
			"plan", "--parallelism", "1", "-c", createStack, "-o", "create.ubp")
		pf, planJSON := openPlanNoop(t, filepath.Join(workDir, "create.ubp"))
		require.Equal(t, runtime.PlanFormatVersion, pf.FormatVersion)
		require.NotContains(t, planJSON, "secret-")
		require.Contains(t, planJSON, `"east"`)
		require.Contains(t, planJSON, `"temporary"`)

		// Apply in a separate fresh process; lookup rotates secret and succeeds.
		mustRunFactoryCLI(t, workDir, basicBin, "apply", "--allow-unencrypted-plan", "create.ubp")
		snap, snapJSON := pullStateSnapshot(t, workDir, basicBin, createStack)
		require.Equal(t, state.CurrentFormatVersion, snap.FormatVersion)
		require.NotContains(t, snapJSON, "secret-")
		require.Nil(t, snap.Find("data-source.session"))
		require.NotNil(t, snap.Find("data-source.persisted"))
		item := snap.Find("resource.item")
		require.NotNil(t, item)
		require.Equal(t, state.ProjectionTemporary, item.Configuration.Members["token"].Kind)
		require.Equal(t, "east", item.Configuration.Members["region"].Value)

		// Refresh in a fresh process acquires a fresh token and preserves format-3 state.
		mustRunFactoryCLI(t, workDir, basicBin, "refresh", "-c", createStack)
		refreshedSnap, refreshedJSON := pullStateSnapshot(t, workDir, basicBin, createStack)
		require.NotContains(t, refreshedJSON, "secret-")
		require.NotNil(t, refreshedSnap.Find("resource.item"))

		// Update in fresh processes.
		updateStack := copyStackFile(
			t, filepath.Join(fixtureRoot, "basic", "stack-update.ub"),
			filepath.Join(workDir, "stacks", "dev.ub"),
		)
		mustRunFactoryCLI(t, workDir, basicBin, "pin", "-c", updateStack)
		mustRunFactoryCLI(t, workDir, basicBin,
			"plan", "--parallelism", "1", "-c", updateStack, "-o", "update.ubp")
		mustRunFactoryCLI(t, workDir, basicBin, "apply", "--allow-unencrypted-plan", "update.ubp")

		// Destroy in fresh processes.
		mustRunFactoryCLI(t, workDir, basicBin,
			"plan", "--destroy", "--parallelism", "1", "-c", updateStack, "-o", "destroy.ubp")
		mustRunFactoryCLI(t, workDir, basicBin, "apply", "--allow-unencrypted-plan", "destroy.ubp")
		finalSnap, finalJSON := pullStateSnapshot(t, workDir, basicBin, updateStack)
		require.NotContains(t, finalJSON, "secret-")
		require.Empty(t, finalSnap.Entries)

		events := readPersistedEvents(t, workDir)
		require.NotEmpty(t, events)
		seqs := map[string]bool{}
		for _, ev := range events {
			require.True(t, ev.HasToken)
			seqs[ev.TokenSeq] = true
		}
		require.Greater(t, len(seqs), 2, "expected rotating tokens across fresh processes")
	})

	t.Run("public sibling drift rejected while persisted data source drift stays checked",
		func(t *testing.T) {
			workDir := t.TempDir()
			stackPath := copyStackFile(
				t, filepath.Join(fixtureRoot, "basic", "stack-create.ub"),
				filepath.Join(workDir, "stacks", "dev.ub"),
			)
			mustRunFactoryCLI(t, workDir, basicBin, "pin", "-c", stackPath)

			// Public configuration drift on apply of saved plan must fail before callbacks.
			mustRunFactoryCLI(t, workDir, basicBin,
				"plan", "--parallelism", "1", "-c", stackPath, "-o", "plan.ubp")
			pf, _ := openPlanNoop(t, filepath.Join(workDir, "plan.ubp"))
			pf.Inputs["region"] = "west"
			body, err := json.Marshal(pf)
			require.NoError(t, err)
			sealed, err := state.Seal(t.Context(), body, state.PayloadTypePlan, encrypters.Noop{})
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(workDir, "drifted.ubp"), sealed, 0o600))
			_, stderr, err := runFactoryCLI(
				t, workDir, basicBin, "apply", "--allow-unencrypted-plan", "drifted.ubp",
			)
			require.Error(t, err)
			require.Contains(t, stderr, "configuration changed since the plan was computed")

			// Ordinary persisted data source drift between plan and apply still fails apply.
			notePath := filepath.Join(workDir, "echo-note.txt")
			require.NoError(t, os.WriteFile(notePath, []byte("before\n"), 0o600))
			mustRunFactoryCLI(t, workDir, basicBin,
				"plan", "--parallelism", "1", "-c", stackPath, "-o", "persisted-drift.ubp")
			require.NoError(t, os.WriteFile(notePath, []byte("after\n"), 0o600))
			_, stderr, err = runFactoryCLI(
				t, workDir, basicBin, "apply", "--allow-unencrypted-plan", "persisted-drift.ubp",
			)
			require.Error(t, err)
			require.Contains(t, stderr, "data source data-source.persisted changed since the plan")
		})

	t.Run("legacy format-2 snapshot upgrades and scrubs temporary configuration",
		func(t *testing.T) {
			workDir := t.TempDir()
			stackPath := copyStackFile(
				t, filepath.Join(fixtureRoot, "basic", "stack-create.ub"),
				filepath.Join(workDir, "stacks", "dev.ub"),
			)
			mustRunFactoryCLI(t, workDir, basicBin, "pin", "-c", stackPath)

			// Seed backing item file so refresh finds the resource.
			require.NoError(t, os.MkdirAll(filepath.Join(workDir, "items"), 0o755))
			require.NoError(t, os.WriteFile(
				filepath.Join(workDir, "items", "one.json"),
				[]byte(`{"ID":"item-one","Value":"v1"}`), 0o600,
			))

			legacyJSON := []byte(`{
  "format-version": 2,
  "factory": {"name": "persist-basic", "version": "v0.0.0", "content-revision": "legacy"},
  "stack": "dev",
  "entries": [
    {
      "address": "data-source.session",
      "composite": false,
      "category": "data-source",
      "binding": {
        "alias": "auth",
        "library-path": "example.com/unobin/persistlib//auth",
        "kind": "token"
      },
      "inputs": {"key": "basic"},
      "outputs": {"secret": "legacy-v2-secret-bytes"}
    },
    {
      "address": "resource.item",
      "composite": false,
      "category": "resource",
      "binding": {
        "alias": "lib",
        "library-path": "example.com/unobin/persistlib",
        "kind": "item"
      },
      "schema-version": 1,
      "inputs": {"name": "one", "value": "v1"},
      "outputs": {"id": "item-one", "value": "v1"},
      "configuration": {
        "base-dir": ".",
        "event-log-path": "events.ndjson",
        "region": "east",
        "token": "legacy-v2-secret-bytes"
      }
    }
  ]
}`)
			legacySnap, err := state.DecodeSnapshot(legacyJSON)
			require.NoError(t, err)
			store, err := local.NewStore(
				filepath.Join(workDir, ".unobin", "state"),
				"persist-basic", "dev", encrypters.Noop{},
			)
			require.NoError(t, err)
			rev, err := store.Write(t.Context(), legacySnap)
			require.NoError(t, err)
			require.NoError(t, store.SetCurrent(t.Context(), rev))

			mustRunFactoryCLI(t, workDir, basicBin, "refresh", "-c", stackPath)
			upgraded, upgradedJSON := pullStateSnapshot(t, workDir, basicBin, stackPath)
			require.Equal(t, state.CurrentFormatVersion, upgraded.FormatVersion)
			require.NotContains(t, upgradedJSON, "legacy-v2-secret-bytes")
			require.NotContains(t, upgradedJSON, "secret-")
			require.Nil(t, upgraded.Find("data-source.session"))
			item := upgraded.Find("resource.item")
			require.NotNil(t, item)
			require.Equal(t, state.ProjectionTemporary, item.Configuration.Members["token"].Kind)
			require.Equal(t, "east", item.Configuration.Members["region"].Value)
		})

	t.Run("composite persisted to unsaved refresh preserves destroy order", func(t *testing.T) {
		v1Bin := buildPersistenceFactory(
			t, "persist-comp", filepath.Join(fixtureRoot, "composite-v1-persisted"),
		)
		v2Bin := buildPersistenceFactory(
			t, "persist-comp", filepath.Join(fixtureRoot, "composite-v2-unsaved"),
		)

		workDir := t.TempDir()
		stackPath := copyStackFile(
			t, filepath.Join(fixtureRoot, "stack-empty.ub"),
			filepath.Join(workDir, "stacks", "dev.ub"),
		)
		mustRunFactoryCLI(t, workDir, v1Bin, "pin", "-c", stackPath)
		mustRunFactoryCLI(t, workDir, v1Bin,
			"plan", "--parallelism", "1", "-c", stackPath, "-o", "create.ubp")
		mustRunFactoryCLI(t, workDir, v1Bin, "apply", "--allow-unencrypted-plan", "create.ubp")

		// Switch to v2 (@persist: false) and run refresh without applying first.
		mustRunFactoryCLI(t, workDir, v2Bin, "pin", "-c", stackPath)
		mustRunFactoryCLI(t, workDir, v2Bin, "refresh", "-c", stackPath)

		snap, snapJSON := pullStateSnapshot(t, workDir, v2Bin, stackPath)
		require.NotContains(t, snapJSON, "secret-")
		require.Nil(t, snap.Find("data-source.token"))
		consumer := snap.Find("resource.consumer")
		require.NotNil(t, consumer)
		require.Equal(t, []string{"resource.prereq"}, consumer.DependsOn)
		require.Equal(t, state.ProjectionTemporary, consumer.Configuration.Members["token"].Kind)

		// Destroy with v2 must delete consumer before prereq.
		require.NoError(t, os.Remove(filepath.Join(workDir, "events.ndjson")))
		mustRunFactoryCLI(t, workDir, v2Bin,
			"plan", "--destroy", "--parallelism", "1", "-c", stackPath, "-o", "destroy.ubp")
		mustRunFactoryCLI(t, workDir, v2Bin, "apply", "--allow-unencrypted-plan", "destroy.ubp")

		events := readPersistedEvents(t, workDir)
		deleteConsumer, deletePrereq := -1, -1
		for i, ev := range events {
			if ev.Op == "delete" && ev.Name == "consumer" {
				deleteConsumer = i
			}
			if ev.Op == "delete" && ev.Name == "prereq" {
				deletePrereq = i
			}
		}
		require.NotEqual(t, -1, deleteConsumer)
		require.NotEqual(t, -1, deletePrereq)
		require.Less(t, deleteConsumer, deletePrereq)
	})

	t.Run("composite with local nonpersistent lookup moves and survives source removal",
		func(t *testing.T) {
			v1Bin := buildPersistenceFactory(
				t, "persist-move", filepath.Join(fixtureRoot, "move-v1-unsaved"),
			)
			v2Bin := buildPersistenceFactory(
				t, "persist-move", filepath.Join(fixtureRoot, "move-v2-moved"),
			)
			v3Bin := buildPersistenceFactory(
				t, "persist-move", filepath.Join(fixtureRoot, "move-v3-removed"),
			)

			workDir := t.TempDir()
			stackPath := copyStackFile(
				t, filepath.Join(fixtureRoot, "stack-empty.ub"),
				filepath.Join(workDir, "stacks", "dev.ub"),
			)
			mustRunFactoryCLI(t, workDir, v1Bin, "pin", "-c", stackPath)
			mustRunFactoryCLI(t, workDir, v1Bin,
				"plan", "--parallelism", "1", "-c", stackPath, "-o", "v1.ubp")
			mustRunFactoryCLI(t, workDir, v1Bin, "apply", "--allow-unencrypted-plan", "v1.ubp")

			// Move composite to resource.moved while keeping nonpersistent local lookup out of state.
			mustRunFactoryCLI(t, workDir, v2Bin, "pin", "-c", stackPath)
			mustRunFactoryCLI(t, workDir, v2Bin,
				"plan", "--parallelism", "1", "-c", stackPath, "-o", "v2.ubp")
			mustRunFactoryCLI(t, workDir, v2Bin, "apply", "--allow-unencrypted-plan", "v2.ubp")

			movedSnap, movedJSON := pullStateSnapshot(t, workDir, v2Bin, stackPath)
			require.NotContains(t, movedJSON, "secret-")
			require.Nil(t, movedSnap.FindScope("resource.app"))
			require.NotNil(t, movedSnap.FindScope("resource.moved"))
			require.NotNil(t, movedSnap.Find("resource.moved/resource.child"))

			// Remove composite from source; refresh and destroy run local @persist: false lookup.
			mustRunFactoryCLI(t, workDir, v3Bin, "pin", "-c", stackPath)
			mustRunFactoryCLI(t, workDir, v3Bin, "refresh", "-c", stackPath)
			mustRunFactoryCLI(t, workDir, v3Bin,
				"plan", "--destroy", "--parallelism", "1", "-c", stackPath, "-o", "destroy.ubp")
			mustRunFactoryCLI(t, workDir, v3Bin, "apply", "--allow-unencrypted-plan", "destroy.ubp")

			finalSnap, _ := pullStateSnapshot(t, workDir, v3Bin, stackPath)
			require.Empty(t, finalSnap.Entries)
			require.Empty(t, finalSnap.Scopes)
		})

	t.Run("removed composite missing nonpersistent caller input fails before mutation",
		func(t *testing.T) {
			v1Bin := buildPersistenceFactory(
				t, "persist-caller", filepath.Join(fixtureRoot, "caller-v1"),
			)
			v2Bin := buildPersistenceFactory(
				t, "persist-caller", filepath.Join(fixtureRoot, "caller-v2-removed"),
			)

			workDir := t.TempDir()
			stackPath := copyStackFile(
				t, filepath.Join(fixtureRoot, "stack-empty.ub"),
				filepath.Join(workDir, "stacks", "dev.ub"),
			)
			mustRunFactoryCLI(t, workDir, v1Bin, "pin", "-c", stackPath)
			mustRunFactoryCLI(t, workDir, v1Bin,
				"plan", "--parallelism", "1", "-c", stackPath, "-o", "v1.ubp")
			mustRunFactoryCLI(t, workDir, v1Bin, "apply", "--allow-unencrypted-plan", "v1.ubp")

			mustRunFactoryCLI(t, workDir, v2Bin, "pin", "-c", stackPath)
			_, stderr, err := runFactoryCLI(t, workDir, v2Bin, "refresh", "-c", stackPath)
			require.Error(t, err)
			require.Contains(t, stderr, "resource.app/resource.child")
			require.Contains(t, stderr, "resource.app")
			require.Contains(t, stderr, "token")

			// Restoring v1 allows clean destroy.
			mustRunFactoryCLI(t, workDir, v1Bin, "pin", "-c", stackPath)
			mustRunFactoryCLI(t, workDir, v1Bin,
				"plan", "--destroy", "--parallelism", "1", "-c", stackPath, "-o", "destroy.ubp")
			mustRunFactoryCLI(t, workDir, v1Bin, "apply", "--allow-unencrypted-plan", "destroy.ubp")
			finalSnap, _ := pullStateSnapshot(t, workDir, v1Bin, stackPath)
			require.Empty(t, finalSnap.Entries)
			require.Empty(t, finalSnap.Scopes)
		})

	t.Run("invalid nonpersistent destination rejected at plan time", func(t *testing.T) {
		badBin := buildPersistenceFactory(
			t, "persist-bad", filepath.Join(fixtureRoot, "invalid-destination"),
		)
		workDir := t.TempDir()
		stackPath := copyStackFile(
			t, filepath.Join(fixtureRoot, "stack-empty.ub"),
			filepath.Join(workDir, "stacks", "dev.ub"),
		)
		mustRunFactoryCLI(t, workDir, badBin, "pin", "-c", stackPath)
		_, stderr, err := runFactoryCLI(t, workDir, badBin,
			"plan", "--parallelism", "1", "-c", stackPath, "-o", "bad.ubp")
		require.Error(t, err)
		require.Contains(t, stderr, "nonpersistent data source values cannot be used here")
	})
}
