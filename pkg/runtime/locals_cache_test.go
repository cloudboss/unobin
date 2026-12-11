package runtime

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/lang"
)

func TestLocalScopeDoesNotLeakComprehensionVariable(t *testing.T) {
	localExpr, err := lang.ParseExpr("<expr>", []byte("tag"))
	require.NoError(t, err)
	compExpr, err := lang.ParseExpr("<expr>", []byte("[for tag in ['leaked']: local.label]"))
	require.NoError(t, err)
	plainExpr, err := lang.ParseExpr("<expr>", []byte("local.label"))
	require.NoError(t, err)

	ls := newLocalScopeFromMap(map[string]lang.Expr{"label": localExpr})
	ctx := &EvalContext{locals: ls}
	got, err := Eval(compExpr, ctx)
	require.NoError(t, err)
	assert.Equal(t, []any{"tag"}, got)

	after, err := Eval(plainExpr, ctx)
	require.NoError(t, err)
	assert.Equal(t, "tag", after)
}
