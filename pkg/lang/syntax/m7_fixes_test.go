package syntax

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/lang/parse"
)

func TestValidateTimeoutRejectsNonPositiveDurations(t *testing.T) {
	for _, raw := range []string{"0s", "-5s"} {
		errs := parse.NewErrorList(0)
		fld := &parse.Field{
			Key:   parse.FieldKey{Kind: parse.FieldIdent, Name: "@timeout"},
			Value: &parse.StringLit{Value: raw},
		}
		validateTimeout(fld, "resource", "db", errs)
		require.Equal(t, 1, errs.Len(), "duration %q", raw)
		assert.Contains(t, errs.Error(), "must be positive")
	}
}

func TestLowerStackFileRejectsDuplicateStateBlock(t *testing.T) {
	errs := parse.NewErrorList(0)
	block := &parse.ObjectLit{
		Fields: []*parse.Field{
			{
				Key:  parse.FieldKey{Kind: parse.FieldIdent, Name: "state"},
				Decl: &parse.SelectorBody{Selector: parse.Selector{Parts: []parse.Ident{{Name: "local"}}}},
			},
			{
				Key:  parse.FieldKey{Kind: parse.FieldIdent, Name: "state"},
				Decl: &parse.SelectorBody{Selector: parse.Selector{Parts: []parse.Ident{{Name: "local"}}}},
			},
		},
	}
	lowerStackFile(parse.Span{}, block, errs, lowerMode{})
	require.Equal(t, 1, errs.Len())
	assert.Contains(t, errs.Error(), `duplicate stack field "state"`)
}
