package protocol

import (
	"bufio"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// maxMessageSize bounds a single Content-Length payload so malformed or
// hostile headers cannot allocate unbounded memory.
const (
	maxMessageSize    = 64 << 20
	maxHeaderLineSize = 64 << 10
	maxHeaderCount    = 128
)

// ReadMessage reads one Content-Length-framed JSON-RPC message body.
func ReadMessage(r io.Reader) ([]byte, error) {
	reader, ok := r.(*bufio.Reader)
	if !ok {
		reader = bufio.NewReader(r)
	}

	length := -1
	headers := 0
	for {
		line, err := readBoundedHeaderLine(reader, maxHeaderLineSize)
		if err != nil {
			return nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		headers++
		if headers > maxHeaderCount {
			return nil, fmt.Errorf("LSP header count exceeds maximum %d", maxHeaderCount)
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			return nil, fmt.Errorf("invalid LSP header: %s", line)
		}
		if strings.EqualFold(name, "Content-Length") {
			parsed, err := strconv.Atoi(strings.TrimSpace(value))
			if err != nil {
				return nil, fmt.Errorf("parse Content-Length: %w", err)
			}
			length = parsed
		}
	}
	if length < 0 {
		return nil, fmt.Errorf("missing Content-Length header")
	}
	if length > maxMessageSize {
		return nil, fmt.Errorf("Content-Length %d exceeds maximum %d", length, maxMessageSize)
	}
	body, err := io.ReadAll(io.LimitReader(reader, int64(length)))
	if err != nil {
		return nil, err
	}
	if len(body) < length {
		return nil, io.ErrUnexpectedEOF
	}
	return body, nil
}

// WriteMessage writes one Content-Length-framed JSON-RPC message body.
func WriteMessage(w io.Writer, body []byte) error {
	if _, err := fmt.Fprintf(w, "Content-Length: %d\r\n\r\n", len(body)); err != nil {
		return err
	}
	_, err := w.Write(body)
	return err
}

func readBoundedHeaderLine(reader *bufio.Reader, limit int) (string, error) {
	var buf []byte
	for {
		frag, err := reader.ReadSlice('\n')
		if len(buf)+len(frag) > limit {
			return "", fmt.Errorf("LSP header line exceeds maximum %d bytes", limit)
		}
		buf = append(buf, frag...)
		if err == nil {
			return string(buf), nil
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		return "", err
	}
}
