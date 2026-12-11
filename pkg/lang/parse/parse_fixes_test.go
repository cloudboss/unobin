package parse

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseTripleQuotedCRLFAndEmptyBody(t *testing.T) {
	tests := []struct {
		name string
		expr string
		want string
	}{
		{
			name: "crlf literal",
			expr: "'''|\r\n  hello\r\n  world\r\n  '''",
			want: "hello\nworld\n",
		},
		{
			name: "empty strip single newline",
			expr: "'''|-\n'''",
			want: "",
		},
		{
			name: "empty strip indented",
			expr: "'''|-\n  '''",
			want: "",
		},
		{
			name: "empty clip crlf",
			expr: "'''|\r\n  '''",
			want: "",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseExpr("test.ub", []byte(tc.expr))
			require.NoError(t, err)
			lit, ok := got.(*StringLit)
			require.True(t, ok, "got %T", got)
			assert.Equal(t, tc.want, lit.Value)
		})
	}
}

func TestParseInterpolatedTripleNULAndTripleBraceEscape(t *testing.T) {
	expr, err := ParseExpr("test.ub", []byte("$'''a\x00b {{ 'ok' }}'''"))
	require.NoError(t, err)
	interp, ok := expr.(*InterpolatedString)
	require.True(t, ok)
	require.Len(t, interp.Parts, 2)
	assert.Equal(t, "a\x00b ", interp.Parts[0].Lit)
	require.NotNil(t, interp.Parts[1].Expr)

	escaped, err := ParseExpr("test.ub", []byte(`$'''\{{{ x }}'''`))
	require.NoError(t, err)
	interp2, ok := escaped.(*InterpolatedString)
	require.True(t, ok)
	require.Len(t, interp2.Parts, 1)
	assert.Equal(t, "{{{ x }}", interp2.Parts[0].Lit)
}

func TestParseRangeSpanAndPositionAtCountUTF8Runes(t *testing.T) {
	src := []byte("'é'")
	expr, err := ParseExpr("utf8.ub", src)
	require.NoError(t, err)
	pos := positionAt(Position{File: "utf8.ub", Line: 1, Column: 1}, src, len(src))
	assert.Equal(t, 4, pos.Column)
	assert.Equal(t, 4, pos.Offset)
	assert.NotNil(t, expr)
}

func TestParseExprRejectsBlockDeclAndTrailingComma(t *testing.T) {
	_, err := ParseExpr("test.ub", []byte("head { a: 1 }"))
	require.Error(t, err)

	_, err = ParseExpr("test.ub", []byte("1,"))
	require.Error(t, err)
}

func TestParseInterpolatedTripleSlotEdgeCases(t *testing.T) {
	t.Run("stray closing paren does not make slot depth negative", func(t *testing.T) {
		_, err := ParseExpr("test.ub", []byte(`$'''{{ ) }}'''`))
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "unterminated interpolation slot")
	})

	t.Run("backslash before newline inside slot string errors on newline", func(t *testing.T) {
		_, err := ParseExpr("test.ub", []byte("$'''|\n  {{ 'unterminated\\\n  rest }}'\n  '''"))
		require.Error(t, err)
	})

	t.Run("interpolatedTripleSource position matches positionAt across utf8 lines", func(t *testing.T) {
		full := []byte("$'''|\n  héllo {{ x }}\n  世界 {{ y }}\n  '''")
		start := Position{File: "utf8.ub", Line: 3, Column: 5, Offset: 20}
		src := newInterpolatedTripleSource(start, full)
		for off := 0; off < len(src.body); off++ {
			assert.Equal(t, positionAt(start, full, off+1), src.position(off))
		}
	})
}
