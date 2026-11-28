package e2etest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/sdk/state"
)

func TestSnapshotNormalizationPreservesPayloads(t *testing.T) {
	snapshot := state.NewSnapshot(state.FactoryInfo{ContentRevision: "abcdef123456"}, "dev")
	cfgProj, err := state.ProjectPublicMap(map[string]any{"token": "content-revision abcdef123456"})
	require.NoError(t, err)
	snapshot.Entries = []*state.Entry{{
		Address: "resource.item", Category: "resource",
		Binding:       &state.Binding{Alias: "example", Export: "item"},
		Configuration: cfgProj,
		Inputs:        map[string]any{"name": "item"}, Outputs: map[string]any{"id": "first"},
		DependsOn: []string{"resource.parent"},
	}}
	dir := t.TempDir()
	checks := []FileCheck{{Path: "snapshot.json", Normalize: "state-snapshot"}}
	write := func() string {
		body, err := state.EncodeSnapshot(snapshot)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "snapshot.json"), body, 0o600))
		files, err := readFileResults(dir, checks)
		require.NoError(t, err)
		files, err = normalizeCaseFileResults(files, checks, "", dir)
		require.NoError(t, err)
		return files["snapshot.json"]
	}
	first := write()
	snapshot.GeneratedAt = snapshot.GeneratedAt.Add(time.Hour)
	snapshot.Factory.ContentRevision = "123456abcdef"
	assert.Equal(t, first, write())
	assert.Contains(t, first, "content-revision abcdef123456")
	var decoded struct {
		Entries []*state.Entry `json:"entries"`
	}
	require.NoError(t, json.Unmarshal([]byte(first), &decoded))
	assert.Equal(t, snapshot.Entries, decoded.Entries)
	snapshot.Entries[0].Outputs["id"] = "second"
	intermediate := write()
	assert.NotEqual(t, first, intermediate)
	goldens := []FileCheck{
		{Path: "created.json", Want: "want/created.json"},
		{Path: "intermediate.json", Want: "want/intermediate.json"},
	}
	files := map[string]string{"created.json": first, "intermediate.json": intermediate}
	require.NoError(t, compareFileGoldens(dir, goldens, files, true))
	require.NoError(t, compareFileGoldens(dir, goldens, files, false))
	files["intermediate.json"] = first
	require.ErrorContains(t, compareFileGoldens(dir, goldens, files, false), "differs from golden")
	snapshot.Entries[0].Outputs["id"] = "first"
	changedCfg, err := state.ProjectPublicMap(map[string]any{"token": "changed"})
	require.NoError(t, err)
	snapshot.Entries[0].Configuration = changedCfg
	assert.NotEqual(t, first, write())
}

func TestSnapshotNormalizationPreservesAdditionalDurableFields(t *testing.T) {
	payload := map[string]any{
		"scopes": []any{map[string]any{
			"arguments": map[string]any{"token": "content-revision abcdef123456"},
			"recipe":    map[string]any{"version": 1, "capture": "sha256:private"},
		}},
		"outputs": map[string]any{"generated-at": "private", "state-rev": "private"},
	}
	body, err := json.Marshal(payload)
	require.NoError(t, err)
	normalized, err := normalizeStateSnapshot(string(body))
	require.NoError(t, err)
	require.JSONEq(t, string(body), normalized)
}

func TestSnapshotNormalizationRejectsInvalidJSON(t *testing.T) {
	for _, body := range []string{`null`, `[]`, `{"entries":[],"entries":[]}`,
		`{} {}`, `{"generated-at":"invalid"}`, `{"factory":{"content-revision":12}}`} {
		t.Run(body, func(t *testing.T) {
			_, err := normalizeStateSnapshot(body)
			require.Error(t, err)
		})
	}
}

func TestValidateFileNormalization(t *testing.T) {
	for _, mode := range []string{"", "state-snapshot", "invalid"} {
		err := validateFiles([]FileCheck{{Path: "snapshot.json", Want: "want.json", Normalize: mode}})
		if mode == "invalid" {
			require.ErrorContains(t, err, "normalize")
		} else {
			require.NoError(t, err)
		}
	}
}
