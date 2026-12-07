package lang

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/constraint"
)

func TestStringFormat(t *testing.T) {
	tests := []struct {
		name    string
		format  string
		valid   []string
		invalid []string
	}{
		{
			name:    "regex",
			format:  constraint.FormatRegex,
			valid:   []string{"^app-[0-9]+$", ""},
			invalid: []string{"[unclosed", "(abc"},
		},
		{
			name:    "ip",
			format:  constraint.FormatIP,
			valid:   []string{"127.0.0.1", "2001:db8::1"},
			invalid: []string{"", "999.0.0.1", "10.0.0.0/8"},
		},
		{
			name:    "cidr",
			format:  constraint.FormatCIDR,
			valid:   []string{"10.0.0.0/16", "2001:db8::/32"},
			invalid: []string{"", "10.0.0.1", "10.0.0.0/33"},
		},
		{
			name:    "base64",
			format:  constraint.FormatBase64,
			valid:   []string{"", "aGVsbG8="},
			invalid: []string{"not-base64!", "aGVsbG8"},
		},
		{
			name:    "positive-duration",
			format:  constraint.FormatPositiveDuration,
			valid:   []string{"1ns", "5s", "2h30m"},
			invalid: []string{"", "0s", "-5s", "5days"},
		},
		{
			name:    "date-time",
			format:  constraint.FormatDateTime,
			valid:   []string{"2026-04-05T12:34:56Z", "2026-04-05T12:34:56-05:00"},
			invalid: []string{"", "2026-04-05", "not-a-timestamp"},
		},
		{
			name:    "json",
			format:  constraint.FormatJSON,
			valid:   []string{`{"a":1}`, `[1,true,null]`, `"ok"`},
			invalid: []string{"", "{bad", "[1,]"},
		},
		{
			name:    "yaml",
			format:  constraint.FormatYAML,
			valid:   []string{"a: 1\nb: two\n", "- one\n- two\n"},
			invalid: []string{"a: [1, 2"},
		},
		{
			name:    "int64",
			format:  constraint.FormatInt64,
			valid:   []string{"0", "-42", "9223372036854775807", "-9223372036854775808"},
			invalid: []string{"", "3.14", "9223372036854775808", "abc"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fn, ok := StringFormat(tt.format)
			require.True(t, ok)
			require.NotNil(t, fn)

			for _, s := range tt.valid {
				assert.True(t, fn(s), "expected %q to be valid %s", s, tt.format)
			}
			for _, s := range tt.invalid {
				assert.False(t, fn(s), "expected %q to be invalid %s", s, tt.format)
			}
		})
	}

	fn, ok := StringFormat("unknown-format")
	assert.False(t, ok)
	assert.Nil(t, fn)
}
