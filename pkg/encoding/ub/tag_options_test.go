package ub

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseTagAllowNonpersistentAndRemainValidation(t *testing.T) {
	tag := ParseTag("token,sensitive,allow-nonpersistent")
	assert.Equal(t, "token", tag.Name)
	assert.True(t, tag.Sensitive)
	assert.True(t, tag.AllowNonpersistent)
	assert.Empty(t, tag.Unknown)

	rem := ParseTag(",remain")
	assert.True(t, rem.Remain)
	require.NoError(t, rem.ValidateRemain())

	badRem := ParseTag("extra,remain")
	require.Error(t, badRem.ValidateRemain())

	badRemOpt := ParseTag(",remain,omitempty")
	require.Error(t, badRemOpt.ValidateRemain())

	typo := ParseTag("host,sensitiv")
	assert.Equal(t, []string{"sensitiv"}, typo.Unknown)
}
