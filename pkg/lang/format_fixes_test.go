package lang

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRenderFieldKeyPreservesStringKeys(t *testing.T) {
	tests := []struct {
		name string
		key  FieldKey
		want string
	}{
		{
			name: "quoted meta-like key stays quoted",
			key:  FieldKey{Kind: FieldString, String: "@type"},
			want: "'@type'",
		},
		{
			name: "quoted plain key stays quoted",
			key:  FieldKey{Kind: FieldString, String: "my-lib"},
			want: "'my-lib'",
		},
		{
			name: "meta identifier stays bare",
			key:  FieldKey{Kind: FieldIdent, Name: "@trigger"},
			want: "@trigger",
		},
		{
			name: "dotted path joins segments",
			key:  FieldKey{Kind: FieldPath, Path: []string{"a", "b"}},
			want: "a.b",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, renderFieldKey(tc.key))
		})
	}
}

func TestSmartColumnBreakPreservesUTF8AndSentinels(t *testing.T) {
	t.Run("multibyte utf8 without break chars", func(t *testing.T) {
		input := strings.Repeat("日本語", 10)
		chunks := smartColumnBreak(input, 7)
		require.Greater(t, len(chunks), 1)
		for _, chunk := range chunks {
			assert.True(t, utf8.ValidString(chunk), "invalid utf8 chunk %q", chunk)
		}
		assert.Equal(t, input, strings.Join(chunks, ""))
	})

	t.Run("sentinel crossing column boundary stays intact", func(t *testing.T) {
		slot := "{{ resource.very-long-name.arn }}"
		sent := paddedSentinel(0, len(slot))
		input := "aaaaaaaaaaaa" + sent + "bbbbbbbbbbbb"
		chunks := smartColumnBreak(input, 20)
		require.Greater(t, len(chunks), 1)

		found := 0
		for _, chunk := range chunks {
			if strings.Contains(chunk, sent) {
				found++
			}
		}
		assert.Equal(t, 1, found, "sentinel was split across chunks: %q", chunks)

		joined := strings.Join(chunks, "\n")
		rendered := substituteSentinels(joined, []string{slot})
		assert.Contains(t, rendered, slot)
		assert.NotContains(t, rendered, "\x00")
		assert.NotContains(t, rendered, "\x01")
	})

	t.Run("sentinel preserves adjacent SOH byte", func(t *testing.T) {
		slot := "{{ input.x }}"
		sent := paddedSentinel(0, len(slot))
		rendered := substituteSentinels(sent+"\x01tail", []string{slot})
		assert.Equal(t, slot+"\x01tail", rendered)
	})
}

func TestWordWrapAtHandlesMultibyteUTF8AndLeadingSpace(t *testing.T) {
	// Multibyte characters count by rune, not byte, so no panic or mid-rune slice.
	in := "日本語テスト こんにちは世界"
	lines := wordWrapAt(in, 8)
	require.Equal(t, []string{"日本語テスト", "こんにちは世界"}, lines)

	// Leading space must not produce an empty first line (which breaks folded strings).
	lines = wordWrapAt(" leadingword nextword", 6)
	require.Equal(t, []string{" leadingword", "nextword"}, lines)
}

func TestRenderStringEscapesNUL(t *testing.T) {
	assert.Equal(t, `'a\0b'`, renderString("a\x00b"))
}
