package lsp

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/lsp/protocol"
)

func TestPositionsUTF16SurrogatePairsAndCRLF(t *testing.T) {
	// '🚀' is 4 UTF-8 bytes and 2 UTF-16 code units; 'é' is 2 UTF-8 bytes and 1 UTF-16 unit.
	text := "a🚀b\r\ncéd\n"
	lines := buildLineInfo(text)

	// After "a🚀" (byte offset 5) is UTF-16 column 3 (1 + 2).
	pos := offsetToLSPWithLines(text, lines, 5)
	assert.Equal(t, protocol.Position{Line: 0, Character: 3}, pos)

	off, ok := lspToOffsetWithLines(text, lines, pos)
	require.True(t, ok)
	assert.Equal(t, 5, off)

	// Second line "céd": 'd' starts at byte offset len("a🚀b\r\ncé") = 10, UTF-16 col 2.
	dByte := len("a🚀b\r\ncé")
	dPos := offsetToLSPWithLines(text, lines, dByte)
	assert.Equal(t, protocol.Position{Line: 1, Character: 2}, dPos)

	dOff, ok := lspToOffsetWithLines(text, lines, dPos)
	require.True(t, ok)
	assert.Equal(t, dByte, dOff)

	// Out-of-bounds line returns false.
	_, ok = lspToOffsetWithLines(text, lines, protocol.Position{Line: 99, Character: 0})
	assert.False(t, ok)
}
