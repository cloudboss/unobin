package lsp

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestStringEndHandlesEscapedBackslash(t *testing.T) {
	single := `'foo\\' + 'bar'`
	assert.Equal(t, len(`'foo\\'`), symbolEnd(single, 0))
	assert.Equal(t, len(`'foo\\'`), singleQuotedLiteralEnd(single, 0))

	double := `"foo\\" + "bar"`
	assert.Equal(t, len(`"foo\\"`), goLocationEnd(double, 0))
}

func TestTokenAtOffsetSkipsCommentsAndPlainStrings(t *testing.T) {
	commentText := "# input.name\n"
	assert.Empty(t, tokenAtOffset(commentText, strings.Index(commentText, "input")).text)

	plainStr := "'input.name'"
	assert.Empty(t, tokenAtOffset(plainStr, strings.Index(plainStr, "input")).text)

	interpStr := "$'prefix {{ input.name }} suffix'"
	assert.Empty(t, tokenAtOffset(interpStr, strings.Index(interpStr, "prefix")).text)
	assert.Equal(t, "input.name",
		tokenAtOffset(interpStr, strings.Index(interpStr, "input")).text)
	assert.Empty(t, tokenAtOffset(interpStr, strings.Index(interpStr, "suffix")).text)
}

func TestCompletionSkipsCommentsAndIncludesDescription(t *testing.T) {
	items := factoryBlockCompletionItems()
	labels := make([]string, 0, len(items))
	for _, item := range items {
		labels = append(labels, item.Label)
	}
	assert.Contains(t, labels, "description")

	commentLine := "# type: "
	assert.True(t, offsetInCommentOrString(commentLine, len(commentLine)-1))
	assert.True(t, offsetInCommentOrString(commentLine, len(commentLine)))
}

func TestTokenAtOffsetHandlesNestedBracesAndStringsInInterpolation(t *testing.T) {
	nested := "$'{{ {a: {b: 1}} }} {{ input.name }}'"
	assert.Equal(t, "input.name",
		tokenAtOffset(nested, strings.Index(nested, "input")).text)

	tripleWithBraces := "$'''{{ '}}' }} {{ input.name }}'''"
	assert.Equal(t, "input.name",
		tokenAtOffset(tripleWithBraces, strings.Index(tripleWithBraces, "input")).text)

	innerString := "$'''{{ 'input.fake' }}'''"
	assert.Empty(t, tokenAtOffset(innerString, strings.Index(innerString, "input")).text)
}
