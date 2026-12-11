package protocol

import (
	"bytes"
	"context"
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

func TestReadMessageRejectsOversizedHeaderLine(t *testing.T) {
	raw := "X-Huge: " + strings.Repeat("a", maxHeaderLineSize+16) + "\r\n\r\n"
	_, err := ReadMessage(strings.NewReader(raw))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "header line exceeds maximum")
}

func TestServerLogsNotificationErrors(t *testing.T) {
	var in bytes.Buffer
	require.NoError(t, WriteMessage(&in, []byte(
		`{"jsonrpc":"2.0","method":"textDocument/didChange","params":{}}`,
	)))
	var out, logBuf bytes.Buffer
	handler := HandlerFunc(func(context.Context, *RequestMessage) (any, *ResponseError) {
		return nil, InvalidParams("bad change")
	})
	srv := NewServerWithOptions(&in, &out, handler, ServerOptions{Log: &logBuf})
	require.NoError(t, srv.Serve(t.Context()))
	assert.Empty(t, out.Bytes())
	assert.Contains(t, logBuf.String(), "textDocument/didChange failed: bad change")
}
