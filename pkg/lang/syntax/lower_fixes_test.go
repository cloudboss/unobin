package syntax

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/lang/parse"
)

func TestTrimTypeSourceHandlesTrailingCommaAndComment(t *testing.T) {
	got := trimTypeSource([]byte(" string, # trailing comment\n"))
	assert.Equal(t, "string", string(got))

	gotHashInStr := trimTypeSource([]byte(" library-config('org/repo#v1'), # comment\n"))
	assert.Equal(t, "library-config('org/repo#v1')", string(gotHashInStr))

	start := parse.Position{File: "test.ub", Line: 1, Column: 1}
	typ, err := parse.ParseTypeAt("test.ub", got, start)
	require.NoError(t, err)
	assert.NotNil(t, typ)

	libTyp, err := parse.ParseTypeAt("test.ub", gotHashInStr, start)
	require.NoError(t, err)
	assert.NotNil(t, libTyp)

	gotTriple := stripTrailingComments([]byte("'''it's # kept''' # stripped\n"))
	assert.Equal(t, "'''it's # kept''' \n", string(gotTriple))
}
