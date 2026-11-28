package jsonvalue

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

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
			} else {
				require.NoError(t, err)
			}
		})
	}
}
