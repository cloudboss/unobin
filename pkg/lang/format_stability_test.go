package lang

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
)

func TestFormatValidParserFixturesAreIdempotent(t *testing.T) {
	dir := filepath.Join("parse", "testdata", "ub", "valid")
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.NotEmpty(t, entries)

	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".ub" {
			continue
		}
		t.Run(entry.Name(), func(t *testing.T) {
			src, err := os.ReadFile(filepath.Join(dir, entry.Name()))
			require.NoError(t, err)
			first := formatString(t, string(src))
			second := formatString(t, first)
			assert.Equal(t, first, second)
		})
	}
}

func TestFormatMultilineExpressionsWithTrailingComments(t *testing.T) {
	src := ubtest.ReadValidFixture(
		t, "testdata/ub/format-stability", "multiline-trailing-comments",
	)
	first := formatString(t, src)
	second := formatString(t, first)
	require.Equal(t, first, second)

	assert.Contains(t, first, "1 + 2 + 3  # keep on arithmetic\n")
	assert.Contains(t, first, "1 + 2,  # keep on array item\n")
	assert.Contains(t, first, "!false,  # keep on prefix item\n")
	assert.Contains(t, first, "if true then 1 else 2,  # keep on conditional item\n")
	assert.Contains(t, first, "1 + 2,  # keep on call arg\n")
	assert.Contains(t, first, "x + 1  # keep on body\n")
	assert.Contains(t, first, "when x > 0  # keep on filter\n")
}
