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
