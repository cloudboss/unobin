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

func TestFormatTripleQuotedWrapPreservesValueAndIdempotence(t *testing.T) {
	opts := FormatOptions{MaxColumn: 40, WrapStrings: true}
	tests := []struct {
		name string
		src  string
	}{
		{
			name: "joined string with internal space",
			src: "A: '''\\\n" +
				"  00000000000000000000000000000000 00000000000000000000000000000000\n" +
				"  '''\n",
		},
		{
			name: "joined string with internal tabs and spaces",
			src: "A: '''\\-\n" +
				"  00000000000000000000000000000000\t  00000000000000000000000000000000\n" +
				"  '''\n",
		},
		{
			name: "joined string decoding to triple quotes",
			src: "A: '''\\\n" +
				"  ''\n" +
				"  '\n" +
				"  '''\n",
		},
		{
			name: "joined string with triple quotes at break boundary",
			src: "A: '''\\-\n" +
				"  00000000000000000000000000000000000 ''' 000000000000000000000000000000\n" +
				"  '''\n",
		},
		{
			name: "folded string with consecutive spaces",
			src: "A: '''>-\n" +
				"  aaaaaaaaaaaaaaaaaaaa  bbbbbbbbbbbbbbbbbbbb\n" +
				"  '''\n",
		},
		{
			name: "folded string with tab adjacent to space",
			src: "A: '''>-\n" +
				"  aaaaaaaaaaaaaaaaaaaa\t bbbbbbbbbbbbbbbbbbbb\n" +
				"  '''\n",
		},
		{
			name: "folded string with more-indented line",
			src: "A: '''>-\n" +
				"   aaaaaaaaaaaaaaaaaaaa bbbbbbbbbbbbbbbbbbbb\n" +
				"  '''\n",
		},
		{
			name: "folded string with triple quote token after space",
			src: "A: '''>-\n" +
				"  aaaaaaaaaaaaaaaaaaaaaaaaaaaaaa ''' bbbbbbbbbbbbbbbbbbbb\n" +
				"  '''\n",
		},
		{
			name: "literal string with carriage return before trailing space",
			src:  "A: '''|\n\r \n'''\n",
		},
		{
			name: "joined string with carriage return before trailing space",
			src:  "A: '''\\-\n  foo\r \n  '''\n",
		},
		{
			name: "folded string with carriage return before trailing space",
			src:  "A: '''>-\n  foo\r \n  '''\n",
		},
		{
			name: "aligned fields with carriage return triple string",
			src:  "A0: 'x'\nA: '''|\n\r \n'''\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f1, err := ParseSource("t.ub", []byte(tt.src))
			require.NoError(t, err)
			lastIdx := len(f1.Body.Fields) - 1
			wantVal := f1.Body.Fields[lastIdx].Value.(*StringLit).Value

			out1, err := FormatWith(f1, opts)
			require.NoError(t, err)

			f2, err := ParseSource("t.ub", out1)
			require.NoError(t, err, "formatted output failed to parse:\n%s", out1)
			gotVal := f2.Body.Fields[lastIdx].Value.(*StringLit).Value
			assert.Equal(t, wantVal, gotVal, "decoded value changed:\n%s", out1)

			out2, err := FormatWith(f2, opts)
			require.NoError(t, err)
			assert.Equal(t, string(out1), string(out2))
		})
	}
}

func TestFormatInterpolatedMultilineFallbackPreservesValue(t *testing.T) {
	tests := []struct {
		name string
		src  string
	}{
		{
			name: "carriage return in multiline interpolated string",
			src:  "A: $'''|\n  {{ x }}\r \n  '''\n",
		},
		{
			name: "nul byte in multiline interpolated string",
			src:  "A: $'''|\n  \x000:\x00 {{ x }}\n  '''\n",
		},
		{
			name: "three open braces in single-quoted interpolated string",
			src:  "A: $'{\\{{'\n",
		},
		{
			name: "escaped double brace before open brace",
			src:  "A: $'\\{{{'\n",
		},
		{
			name: "escaped double brace before slot",
			src:  "A: $'\\{{{{ x }}'\n",
		},
		{
			name: "three open braces before slot",
			src:  "A: $'{\\{{{{ x }}'\n",
		},
		{
			name: "three open braces before slot in triple-quoted interpolated string",
			src:  "A: $'''{\\{{{{ x }}'''\n",
		},
		{
			name: "joined interpolated string with brace line before slot",
			src:  "A: $'''\\-\n  {\n  {{ x }}\n  '''\n",
		},
		{
			name: "joined interpolated string with backslash line before slot",
			src:  "A: $'''\\-\n  \\\n  {{ x }}\n  '''\n",
		},
		{
			name: "long single-quoted interpolated string with backslash before slot",
			src:  "A: $'a bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\\\\{{ x }}'\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f1, err := ParseSource("t.ub", []byte(tt.src))
			require.NoError(t, err)
			wantParts := f1.Body.Fields[0].Value.(*InterpolatedString).Parts

			out1, err := FormatWith(f1, FormatOptions{MaxColumn: 40, WrapStrings: true})
			require.NoError(t, err)

			f2, err := ParseSource("t.ub", out1)
			require.NoError(t, err, "formatted output failed to parse:\n%s", out1)
			gotParts := f2.Body.Fields[0].Value.(*InterpolatedString).Parts
			require.Len(t, gotParts, len(wantParts))
			for i := range wantParts {
				assert.Equal(t, wantParts[i].Lit, gotParts[i].Lit)
			}

			out2, err := FormatWith(f2, FormatOptions{MaxColumn: 40, WrapStrings: true})
			require.NoError(t, err)
			assert.Equal(t, string(out1), string(out2))
		})
	}
}
