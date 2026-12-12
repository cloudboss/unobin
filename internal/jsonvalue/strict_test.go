package jsonvalue

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStoredDocumentLimits(t *testing.T) {
	var got strings.Builder
	for _, count := range []int{99_999, 100_000, 100_001} {
		data := []byte("[" + strings.Repeat("0,", count-2) + "0]")
		fmt.Fprintln(&got, count, CheckStrict(data), CheckStored(data))
	}
	for _, depth := range []int{255, 256, 257} {
		data := []byte(strings.Repeat("[", depth) + "0" + strings.Repeat("]", depth))
		fmt.Fprintln(&got, depth, CheckStrict(data), CheckStored(data))
	}
	want, err := os.ReadFile("testdata/limits.txt")
	require.NoError(t, err)
	require.Equal(t, string(want), got.String())
}

func TestCheckStrict(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		wantErr bool
	}{
		{name: "valid object", input: `{"a":1,"b":[true,null,"x"]}`},
		{name: "valid empty", input: `{}`},
		{name: "duplicate top-level key", input: `{"a":1,"a":2}`, wantErr: true},
		{name: "duplicate nested key", input: `{"outer":{"k":1,"k":2}}`, wantErr: true},
		{name: "trailing token", input: `{"a":1} {"b":2}`, wantErr: true},
		{name: "trailing garbage", input: `123abc`, wantErr: true},
		{name: "empty input", input: ``, wantErr: true},
		{name: "invalid utf8", input: "\"\xff\"", wantErr: true},
		{
			name:    "excessive depth",
			input:   strings.Repeat("[", 260) + strings.Repeat("]", 260),
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckStrict([]byte(tt.input))
			if tt.wantErr {
				require.Error(t, err)
				require.Error(t, CheckStored([]byte(tt.input)))
			} else {
				require.NoError(t, err)
				require.NoError(t, CheckStored([]byte(tt.input)))
			}
		})
	}
}
