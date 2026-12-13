package factorycli

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
)

func TestPlanApplyKeepsStackFloatInput(t *testing.T) {
	factory := ubtest.ReadValidFixture(t, "testdata/ub/numeric-fidelity", "factory")
	stack := ubtest.ReadValidFixture(t, "testdata/ub/numeric-fidelity", "stack")
	info := testInfo(t, factory)
	require.NoError(t, os.WriteFile("dev.ub", []byte(stack), 0o600))

	run := func(args ...string) string {
		t.Helper()
		out, stderr, err := runFactoryCommand(info, args...)
		require.NoError(t, err, "%s %s", out, stderr)
		return out
	}
	run("pin", "-c", "dev.ub")
	run("validate", "-c", "dev.ub")
	run("plan", "-c", "dev.ub", "-o", "dev.ubp")
	run("apply", "--allow-unencrypted-plan", "dev.ubp")
	out := run("output", "-c", "dev.ub", "--format", "json", "half")

	var doc map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &doc))
	assert.Equal(t, 1.5, doc["value"])
}

func TestSameJSONValueDistinguishesIntAndFloat(t *testing.T) {
	assert.False(t, sameJSONValue(int64(3), float64(3)))
	assert.True(t, sameJSONValue(float64(3), float64(3)))
	assert.True(t, sameJSONValue(int64(3), int64(3)))
}
