package root

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestVersionCommandFormats(t *testing.T) {
	setCLIVersion(t, "v1.2.3")

	textOut, err := runCommand(t, "version")
	require.NoError(t, err)
	assert.Equal(t, "v1.2.3\n", textOut)

	jsonOut, err := runCommand(t, "version", "--format", "json")
	require.NoError(t, err)
	var doc versionResult
	require.NoError(t, json.Unmarshal([]byte(jsonOut), &doc))
	assert.Equal(t, "version", doc.Kind)
	assert.Equal(t, "v1.2.3", doc.Version)

	ubOut, err := runCommand(t, "version", "--format", "unobin")
	require.NoError(t, err)
	assert.Contains(t, ubOut, "v1.2.3")

	_, err = runCommand(t, "version", "--format", "xml")
	require.Error(t, err)
}

func TestPrintGraphAndCheckMachineFormats(t *testing.T) {
	setCLIVersion(t, "dev")
	core := findUnobinRoot(t)
	factoryDir := filepath.Join("testdata", "ub", "check-command", "valid", "default-factory")

	for _, format := range []string{"text", "dot", "json", "unobin"} {
		out, err := runCommand(
			t, "print-graph", "-p", factoryDir, "--format", format, "--replace-unobin", core,
		)
		require.NoError(t, err, "format=%s", format)
		if format != "text" {
			assert.NotEmpty(t, out)
		}
		if format == "dot" {
			assert.Contains(t, out, "digraph")
		}
		if format == "json" {
			var doc map[string]any
			require.NoError(t, json.Unmarshal([]byte(out), &doc))
			assert.Equal(t, "graph", doc["kind"])
		}
	}

	_, err := runCommand(t, "print-graph", "-p", factoryDir, "--format", "bogus")
	require.Error(t, err)

	checkJSON, err := runCommand(
		t, "check", "-p", factoryDir, "--format", "json", "--replace-unobin", core,
	)
	require.NoError(t, err)
	var checkDoc map[string]any
	require.NoError(t, json.Unmarshal([]byte(checkJSON), &checkDoc))
	assert.Equal(t, "check-result", checkDoc["kind"])
}
