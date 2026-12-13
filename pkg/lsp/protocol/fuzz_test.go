package protocol

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"testing"
	"testing/iotest"
)

func FuzzReadMessage(f *testing.F) {
	f.Add([]byte("Content-Length: 2\r\n\r\n{}"))
	f.Add([]byte("Content-Length: 67108864\r\n\r\n"))
	f.Add([]byte("Content-Type: application/vscode-jsonrpc\r\nContent-Length: 4\r\n\r\nnull"))
	f.Add([]byte("Content-Length: 2\r\n\r\n{}Content-Length: 2\r\n\r\n[]"))
	f.Add([]byte("Content-Length: -1\r\n\r\n"))
	f.Add([]byte("BadHeader\r\n\r\n"))

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 16<<10 {
			return
		}
		msgs1, err1 := readAllFrames(bufio.NewReader(bytes.NewReader(data)))
		msgs2, err2 := readAllFrames(bufio.NewReader(iotest.OneByteReader(bytes.NewReader(data))))

		if (err1 == nil) != (err2 == nil) {
			t.Fatalf("chunked read error mismatch: full=%v oneByte=%v", err1, err2)
		}
		if len(msgs1) != len(msgs2) {
			t.Fatalf("chunked read count mismatch: full=%d oneByte=%d", len(msgs1), len(msgs2))
		}
		for i := range msgs1 {
			if !bytes.Equal(msgs1[i], msgs2[i]) {
				t.Fatalf("frame %d mismatch between full and one-byte read", i)
			}
			var buf bytes.Buffer
			if err := WriteMessage(&buf, msgs1[i]); err != nil {
				t.Fatalf("WriteMessage failed: %v", err)
			}
			got, err := ReadMessage(bufio.NewReader(&buf))
			if err != nil {
				t.Fatalf("ReadMessage failed on WriteMessage output: %v", err)
			}
			if !bytes.Equal(msgs1[i], got) {
				t.Fatalf("framing inverse mismatch: want=%q got=%q", msgs1[i], got)
			}
		}
	})
}

func readAllFrames(r *bufio.Reader) ([][]byte, error) {
	var out [][]byte
	for {
		msg, err := ReadMessage(r)
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		out = append(out, msg)
	}
}

func FuzzIDJSON(f *testing.F) {
	f.Add([]byte(`1`))
	f.Add([]byte(`"req-1"`))
	f.Add([]byte(`null`))
	f.Add([]byte(`true`))
	f.Add([]byte(`{}`))
	f.Add([]byte(`123 trailing`))

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 256 {
			return
		}
		var fresh ID
		errFresh := json.Unmarshal(data, &fresh)

		reused := ID{kind: idKindString, text: "stale", number: json.Number("999")}
		errReused := json.Unmarshal(data, &reused)

		if (errFresh == nil) != (errReused == nil) {
			t.Fatalf("ID Unmarshal error mismatch fresh=%v reused=%v", errFresh, errReused)
		}
		if errFresh != nil {
			return
		}
		if fresh != reused {
			t.Fatalf("ID reuse left stale fields: fresh=%#v reused=%#v", fresh, reused)
		}
		encoded, err := json.Marshal(fresh)
		if err != nil {
			t.Fatalf("ID Marshal failed: %v", err)
		}
		if !json.Valid(encoded) {
			t.Fatalf("ID Marshal emitted invalid JSON: %q", encoded)
		}
	})
}

func FuzzProtocolServer(f *testing.F) {
	var seed bytes.Buffer
	_ = WriteMessage(&seed, []byte(`{"jsonrpc":"2.0","id":1,"method":"ping","params":{}}`))
	_ = WriteMessage(&seed, []byte(`{"jsonrpc":"2.0","method":"notify","params":{}}`))
	f.Add(seed.Bytes())
	f.Add([]byte("Content-Length: 4\r\n\r\n{bad"))

	f.Fuzz(func(t *testing.T, stream []byte) {
		if len(stream) > 16<<10 {
			return
		}
		var out, trace, logBuf bytes.Buffer
		handler := HandlerFunc(func(_ context.Context, req *RequestMessage) (any, *ResponseError) {
			if req.Method == "fail" {
				return nil, InvalidParams("bad")
			}
			return map[string]any{"ok": true}, nil
		})
		srv := NewServerWithOptions(
			bytes.NewReader(stream), &out, handler,
			ServerOptions{Trace: &trace, Log: &logBuf},
		)
		_ = srv.Serve(context.Background())

		frames, err := readAllFrames(bufio.NewReader(&out))
		if err != nil {
			t.Fatalf("server wrote malformed frames: %v", err)
		}
		for _, frame := range frames {
			if !json.Valid(frame) {
				t.Fatalf("server emitted invalid JSON frame: %q", frame)
			}
		}
		for line := range bytes.SplitSeq(bytes.TrimSpace(trace.Bytes()), []byte("\n")) {
			if len(line) == 0 {
				continue
			}
			if !json.Valid(line) {
				t.Fatalf("server emitted invalid NDJSON trace line: %q", line)
			}
		}
	})
}
