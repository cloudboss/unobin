package document

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEncodeYAMLAllowsPrefixSubsliceAndEmptySlices(t *testing.T) {
	outer := make([]any, 2)
	outer[0] = "first"
	outer[1] = outer[:1]

	out, err := EncodeYAML(outer)
	require.NoError(t, err)
	assert.Contains(t, out, "- first")

	emptyNested := []any{[]any{}, []any{}}
	out, err = EncodeYAML(emptyNested)
	require.NoError(t, err)
	assert.Contains(t, out, "[]")

	cyclic := make([]any, 1)
	cyclic[0] = cyclic
	_, err = EncodeYAML(cyclic)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cycle")
}

func TestEncodeYAMLEnforcesStringByteBudget(t *testing.T) {
	half := strings.Repeat("a", maxBytes/2+1)
	_, err := EncodeYAML([]any{half, half})
	require.ErrorContains(t, err, "exceeds limits")
}

func TestEncodeYAMLStringEdgeCases(t *testing.T) {
	cases := []struct {
		name  string
		value any
	}{
		{"tab newline", "\t\n"},
		{"tab newline text", "\t\nhello"},
		{"tab newline in map value", map[string]any{"k": "\t\n"}},
		{"tab newline in list", []any{"\t\n"}},
		{"tab newline map key", map[string]any{"\t\n": "v"}},
		{"newline then tab", "\n\t\n"},
		{"text newline tab", "a\n\t\n"},
		{"space tab newline", " \t\n"},
		{"overflow float string", "1e400"},
		{"underflow float string", "1e-4000"},
		{"negative hex overflow string", "-0x8000000000000001"},
		{"positive hex overflow string", "0x10000000000000000"},
		{"octal overflow string", "+0o7777777777777777777777"},
		{"huge int string", strings.Repeat("9", 310)},
		{"overflow float map key", map[string]any{"1e400": "v"}},
		{"line separator", "\u2028"},
		{"paragraph separator", "\u2029"},
		{"inline line separator", "a\u2028b"},
		{"line separator in map", map[string]any{"k": "\u2028"}},
		{"line separator with newline", "a\u2028\nb"},
		{"trailing line separator", "a\u2028"},
		{"crlf", "a\r\nb"},
		{"cr only", "a\rb"},
		{"nel", "a\u0085b"},
		{"bom", "\ufeff"},
		{"bom prefix", "\ufeffhello"},
		{"bom suffix", "hello\ufeff"},
		{"nul", "a\x00b"},
		{"long plain dash", strings.Repeat("a", 85) + " - x"},
		{"long plain map dash", map[string]any{"k": strings.Repeat("a", 85) + " - x"}},
		{"long plain doc sep", strings.Repeat("a", 85) + " ---"},
		{"long plain map key", map[string]any{strings.Repeat("a", 130): "v"}},
		{"long double space", strings.Repeat("a", 85) + "  b"},
		{"long space tab", strings.Repeat("a", 85) + " \tb"},
		{"multiline doc sep", "a\n---\nb\n"},
		{"multiline doc end", "a\n...\nb\n"},
		{"only newlines", "\n\n"},
		{"leading newline", "\na"},
		{"leading space newline", " a\n"},
		{"trailing space newline", "a\n "},
		{"empty key", map[string]any{"": "v"}},
		{"multiline key", map[string]any{"a\nb": "v"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			encoded, err := EncodeYAML(tc.value)
			require.NoError(t, err)
			decoded, err := DecodeYAML(encoded)
			require.NoError(t, err, "encoded:\n%s", encoded)
			require.Equal(t, tc.value, decoded, "encoded:\n%s", encoded)
		})
	}
}
