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

func TestFormatParenthesizedExpressionsAreIdempotent(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "wrapped logical call argument",
			src: "A {\n" +
				"  A: ''\n" +
				"}\n" +
				"A0: ''\n" +
				"A0: '0000000000000000000000000000000'\n" +
				"A:  A(0000)\n" +
				"A: A(\n" +
				"  (\n" +
				"    {\n" +
				"      A: 000\n" +
				"    }\n" +
				"    || 0\n" +
				"  ),\n" +
				")\n",
			want: "A {\n" +
				"  A: ''\n" +
				"}\n" +
				"A0: ''\n" +
				"A0: '0000000000000000000000000000000'\n" +
				"A:  A(0000)\n" +
				"A: A(\n" +
				"  (\n" +
				"    {\n" +
				"      A: 000\n" +
				"    }\n" +
				"    || 0\n" +
				"  ),\n" +
				")\n",
		},
		{
			name: "call with multiple wrapped logical arguments and comments",
			src: "x: fn(\n" +
				"  {\n" +
				"    a: 1\n" +
				"  } || 0,  # keep on first\n" +
				"  {\n" +
				"    b: 2\n" +
				"  } && 1,\n" +
				"  # trailing comment\n" +
				")\n",
			want: "x: fn(\n" +
				"  (\n" +
				"    {\n" +
				"      a: 1\n" +
				"    }\n" +
				"    || 0\n" +
				"  ),  # keep on first\n" +
				"  (\n" +
				"    {\n" +
				"      b: 2\n" +
				"    }\n" +
				"    && 1\n" +
				"  ),\n" +
				"  # trailing comment\n" +
				")\n",
		},
		{
			name: "array with wrapped logical elements and comments",
			src: "x: [\n" +
				"  {\n" +
				"    a: 1\n" +
				"  } || 0,  # keep on first\n" +
				"  {\n" +
				"    b: 2\n" +
				"  } && 1,\n" +
				"  # trailing comment\n" +
				"]\n",
			want: "x: [\n" +
				"  (\n" +
				"    {\n" +
				"      a: 1\n" +
				"    }\n" +
				"    || 0\n" +
				"  ),  # keep on first\n" +
				"  (\n" +
				"    {\n" +
				"      b: 2\n" +
				"    }\n" +
				"    && 1\n" +
				"  ),\n" +
				"  # trailing comment\n" +
				"]\n",
		},
		{
			name: "intentional blank lines around parenthesized elements stay",
			src: "x: [\n" +
				"\n" +
				"  (\n" +
				"    {\n" +
				"      a: 1\n" +
				"    }\n" +
				"    || 0\n" +
				"  ),\n" +
				"\n" +
				"  (\n" +
				"    {\n" +
				"      b: 2\n" +
				"    }\n" +
				"    && 1\n" +
				"  ),\n" +
				"]\n",
			want: "x: [\n" +
				"\n" +
				"  (\n" +
				"    {\n" +
				"      a: 1\n" +
				"    }\n" +
				"    || 0\n" +
				"  ),\n" +
				"\n" +
				"  (\n" +
				"    {\n" +
				"      b: 2\n" +
				"    }\n" +
				"    && 1\n" +
				"  ),\n" +
				"]\n",
		},
		{
			name: "multiline dot path index in array and call",
			src: "a: [\n" +
				"  x[{\n" +
				"    k: 1\n" +
				"  }],\n" +
				"  2,\n" +
				"]\n" +
				"b: fn(\n" +
				"  x[{\n" +
				"    k: 1\n" +
				"  }],\n" +
				"  2,\n" +
				")\n",
			want: "a: [\n" +
				"  x[{\n" +
				"    k: 1\n" +
				"  }],\n" +
				"  2,\n" +
				"]\n" +
				"b: fn(\n" +
				"  x[{\n" +
				"    k: 1\n" +
				"  }],\n" +
				"  2,\n" +
				")\n",
		},
		{
			name: "comprehension with wrapped logical clauses and comments",
			src: "a: [\n" +
				"  for x in {\n" +
				"    k: 1\n" +
				"  } || 0 :  # keep on source\n" +
				"  {\n" +
				"    v: 2\n" +
				"  } || 1  # keep on value\n" +
				"  # before when\n" +
				"  when {\n" +
				"    f: 3\n" +
				"  } && 1  # keep on filter\n" +
				"  # end comment\n" +
				"]\n",
			want: "a: [\n" +
				"  for x in (\n" +
				"    {\n" +
				"      k: 1\n" +
				"    }\n" +
				"    || 0\n" +
				"  ) :  # keep on source\n" +
				"  (\n" +
				"    {\n" +
				"      v: 2\n" +
				"    }\n" +
				"    || 1\n" +
				"  )  # keep on value\n" +
				"  # before when\n" +
				"  when (\n" +
				"    {\n" +
				"      f: 3\n" +
				"    }\n" +
				"    && 1\n" +
				"  )  # keep on filter\n" +
				"  # end comment\n" +
				"]\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			first := formatString(t, tt.src)
			assert.Equal(t, tt.want, first)
			second := formatString(t, first)
			assert.Equal(t, first, second)
		})
	}
}

func TestFormatRightAssociatedLogicalWrapIsIdempotent(t *testing.T) {
	opts := FormatOptions{MaxColumn: 40}
	src := "x: aaaaaaaaaa || (bbbbbbbbbb || cccccccc)\n"
	want := "x: (\n  aaaaaaaaaa\n  || (bbbbbbbbbb || cccccccc)\n)\n"

	f1, err := ParseSource("t.ub", []byte(src))
	require.NoError(t, err)
	out1, err := FormatWith(f1, opts)
	require.NoError(t, err)
	assert.Equal(t, want, string(out1))

	f2, err := ParseSource("t.ub", out1)
	require.NoError(t, err)
	out2, err := FormatWith(f2, opts)
	require.NoError(t, err)

	assert.Equal(t, string(out1), string(out2))
}

func TestFormatPrefixAndDotPathAlignmentIsIdempotent(t *testing.T) {
	tests := []struct {
		name string
		opts FormatOptions
		src  string
		want string
	}{
		{
			name: "multiline prefix array breaks alignment group",
			src:  "A0:A(#20\n9\n)XY87:![0000000\n#\n]A0:0",
			want: "A0: A(\n" +
				"  #20\n" +
				"  9,\n" +
				")\n" +
				"XY87: ![\n" +
				"  0000000,\n" +
				"  #\n" +
				"]\n" +
				"A0: 0\n",
		},
		{
			name: "prefix object near max column breaks alignment group",
			opts: FormatOptions{MaxColumn: 40},
			src:  "very-long-key: 1\na: !{ x: '1234567890123456' }\n",
			want: "very-long-key: 1\na: !{ x: '1234567890123456' }\n",
		},
		{
			name: "multiline dot-path index breaks alignment group",
			src: "long-key: x[{\n" +
				"  k: 1\n" +
				"}]\n" +
				"a: 2\n",
			want: "long-key: x[{\n" +
				"  k: 1\n" +
				"}]\n" +
				"a: 2\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f1, err := ParseSource("t.ub", []byte(tt.src))
			require.NoError(t, err)
			out1, err := FormatWith(f1, tt.opts)
			require.NoError(t, err)
			assert.Equal(t, tt.want, string(out1))

			f2, err := ParseSource("t.ub", out1)
			require.NoError(t, err)
			out2, err := FormatWith(f2, tt.opts)
			require.NoError(t, err)
			assert.Equal(t, string(out1), string(out2))
		})
	}
}

func TestFormatWrappedStringsInArraysAndCallsAreIdempotent(t *testing.T) {
	opts := FormatOptions{MaxColumn: 40, WrapStrings: true}
	tests := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "array with wrapped single-quoted string uses per-line layout",
			src:  "A: ['0000000000000000000000000000000000000', '', '']\n",
			want: "A: [\n" +
				"  '''\\-\n" +
				"    0000000000000000000\n" +
				"    000000000000000000\n" +
				"    ''',\n" +
				"  '',\n" +
				"  '',\n" +
				"]\n",
		},
		{
			name: "call with wrapped single-quoted string uses per-line layout",
			src:  "A: fn('0000000000000000000000000000000000000', '', '')\n",
			want: "A: fn(\n" +
				"  '''\\-\n" +
				"    0000000000000000000\n" +
				"    000000000000000000\n" +
				"    ''',\n" +
				"  '',\n" +
				"  '',\n" +
				")\n",
		},
		{
			name: "oversized unwrapped string does not widen later packed lines",
			src: "A: [\n" +
				"  'aaaaaaaaaaaaaaaaaaaaaaaa  aaaaaaaaaaaaaaaaaaaaaaaa',\n" +
				"  '0123456789',\n" +
				"  'abcdefghijklmnopqrstuvwxyz01234',\n" +
				"]\n",
			want: "A: [\n" +
				"  'aaaaaaaaaaaaaaaaaaaaaaaa  aaaaaaaaaaaaaaaaaaaaaaaa',\n" +
				"  '0123456789',\n" +
				"  'abcdefghijklmnopqrstuvwxyz01234',\n" +
				"]\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f1, err := ParseSource("t.ub", []byte(tt.src))
			require.NoError(t, err)
			out1, err := FormatWith(f1, opts)
			require.NoError(t, err)
			assert.Equal(t, tt.want, string(out1))

			f2, err := ParseSource("t.ub", out1)
			require.NoError(t, err)
			out2, err := FormatWith(f2, opts)
			require.NoError(t, err)
			assert.Equal(t, string(out1), string(out2))
		})
	}
}
