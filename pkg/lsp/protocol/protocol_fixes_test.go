package protocol

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadMessageRejectsOversizedContentLength(t *testing.T) {
	raw := "Content-Length: 999999999\r\n\r\n{}"
	_, err := ReadMessage(strings.NewReader(raw))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "exceeds maximum")
}

func TestIDUnmarshalNullStaysUnset(t *testing.T) {
	var id ID
	require.NoError(t, json.Unmarshal([]byte("null"), &id))
	_, isStr := id.String()
	_, isNum := id.Number()
	assert.False(t, isStr)
	assert.False(t, isNum)

	encoded, err := json.Marshal(id)
	require.NoError(t, err)
	assert.Equal(t, "null", string(encoded))
}
