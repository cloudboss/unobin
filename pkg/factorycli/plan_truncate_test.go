package factorycli

import (
	"bytes"
	"encoding/base64"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/asset"
	"github.com/cloudboss/unobin/pkg/runtime"
)

func TestFormatOmittedSize(t *testing.T) {
	tests := []struct {
		name    string
		omitted string
		want    string
	}{
		{name: "single char", omitted: "x", want: "(+1 char)"},
		{name: "small ascii", omitted: "hello world", want: "(+11 chars)"},
		{name: "multibyte runes under 1KB", omitted: "héllo☃", want: "(+6 chars)"},
		{name: "exact 1KB", omitted: strings.Repeat("a", 1024), want: "(+1.0 KB)"},
		{name: "kilobytes", omitted: strings.Repeat("a", 2560), want: "(+2.5 KB)"},
		{name: "megabytes", omitted: strings.Repeat("a", 1572864), want: "(+1.5 MB)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, formatOmittedSize(tt.omitted))
		})
	}
}

func TestFormatPlanValue(t *testing.T) {
	assetKey := base64.RawURLEncoding.EncodeToString([]byte("tree\x00very/long/path/main.go"))
	assetToken := "unobin-asset:v1:path:" + strings.Repeat("0", 64) + ":" + assetKey

	tests := []struct {
		name      string
		value     any
		maxLen    int
		want      string
		truncated bool
	}{
		{
			name:      "disabled truncation returns full string",
			value:     strings.Repeat("word ", 60),
			maxLen:    0,
			want:      formatValue(strings.Repeat("word ", 60)),
			truncated: false,
		},
		{
			name:      "short string unchanged",
			value:     "short value",
			maxLen:    40,
			want:      "'short value'",
			truncated: false,
		},
		{
			name:      "string breaks at word boundary and keeps quotes",
			value:     "A Backup resource is a request for a PostgreSQL backup by the user.",
			maxLen:    40,
			want:      "'A Backup resource is a request for...' (+33 chars)",
			truncated: true,
		},
		{
			name:      "url string breaks after slash",
			value:     "https://example.com/api/v2/very/long/path/that/exceeds/limit",
			maxLen:    40,
			want:      "'https://example.com/api/v2/very/...' (+28 chars)",
			truncated: true,
		},
		{
			name:      "arn string breaks after punctuation",
			value:     "arn:aws:iam::123456789012:role/service-account-production-runner",
			maxLen:    45,
			want:      "'arn:aws:iam::123456789012:role/service-...' (+25 chars)",
			truncated: true,
		},
		{
			name:      "blob without break chars cuts at limit",
			value:     "abcdefghijklmnopqrstuvwxyz0123456789ABCDEFGHIJ",
			maxLen:    25,
			want:      "'abcdefghijklmnopqrst...' (+26 chars)",
			truncated: true,
		},
		{
			name:      "string with escaped newline breaks cleanly before newline escape",
			value:     "first line of text\nsecond line of text that is longer",
			maxLen:    30,
			want:      "'first line of text...' (+36 chars)",
			truncated: true,
		},
		{
			name:      "escape sequence is not split at hard limit",
			value:     "aaaaaaaaaaaaaaaaaa'bbbbbbbbbbbbbbbbbbbb",
			maxLen:    24,
			want:      "'aaaaaaaaaaaaaaaaaa...' (+22 chars)",
			truncated: true,
		},
		{
			name:      "leading spaces before long word do not produce empty prefix",
			value:     "    abcdefghijklmnopqrstuvwxyz",
			maxLen:    20,
			want:      "'    abcdefghijk...' (+15 chars)",
			truncated: true,
		},
		{
			name:      "string at exact max length is not truncated",
			value:     "123456789012345678",
			maxLen:    20,
			want:      "'123456789012345678'",
			truncated: false,
		},
		{
			name:      "multibyte utf8 string cuts on rune boundary",
			value:     "αβγδεζηθικλμνξοπρστυφχψω",
			maxLen:    15,
			want:      "'αβγδεζηθικ...' (+14 chars)",
			truncated: true,
		},
		{
			name: "map breaks cleanly after comma",
			value: map[string]any{
				"apiVersion": "apiextensions.k8s.io/v1",
				"kind":       "CustomResourceDefinition",
				"spec":       map[string]any{"group": "postgresql.cnpg.io"},
			},
			maxLen: 80,
			want: "{apiVersion: 'apiextensions.k8s.io/v1', " +
				"kind: 'CustomResourceDefinition', ... (+37 chars)",
			truncated: true,
		},
		{
			name:      "large map reports kilobytes omitted",
			value:     map[string]any{"apiVersion": "v1", "payload": strings.Repeat("x", 2048)},
			maxLen:    40,
			want:      "{apiVersion: 'v1', payload: ... (+2.0 KB)",
			truncated: true,
		},
		{
			name:      "asset string reference is never truncated",
			value:     assetToken,
			maxLen:    10,
			want:      "<asset.tree['very/long/path/main.go'].path>",
			truncated: false,
		},
		{
			name:      "asset PathRef is never truncated",
			value:     asset.PathRef(assetToken),
			maxLen:    10,
			want:      "<asset.tree['very/long/path/main.go'].path>",
			truncated: false,
		},
		{
			name:      "pending value is never truncated",
			value:     runtime.PendingValue{Refs: []string{"resource.core.thing.very-long-name.output"}},
			maxLen:    10,
			want:      "<resource.core.thing.very-long-name.output>",
			truncated: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, truncated := formatPlanValue(tt.value, tt.maxLen)
			assert.Equal(t, tt.truncated, truncated)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestPrintPlanTruncatesAndSupportsFull(t *testing.T) {
	longDesc := strings.Repeat("word ", 80) + "end"
	plan := &runtime.Plan{
		Steps: []*runtime.PlanStep{
			{
				Address:  "resource.core.thing.big",
				Kind:     runtime.NodeResource,
				Decision: runtime.DecisionCreate,
				Inputs: map[string]any{
					"description": longDesc,
				},
			},
		},
	}

	var truncatedOut bytes.Buffer
	printPlanWithOptions(&truncatedOut, plan, planRenderOptions{})
	gotTrunc := truncatedOut.String()
	require.Contains(t, gotTrunc, "description: 'word ")
	require.Contains(t, gotTrunc, "...' (+")
	require.Contains(t, gotTrunc, "Pass --full to show complete values.")
	require.NotContains(t, gotTrunc, "end'")

	var fullOut bytes.Buffer
	printPlanWithOptions(&fullOut, plan, planRenderOptions{full: true})
	gotFull := fullOut.String()
	require.Contains(t, gotFull, formatValue(longDesc))
	require.NotContains(t, gotFull, "Pass --full")
}

func TestPrintPlanTruncatesDriftAndMarksHiddenDiff(t *testing.T) {
	prefix := strings.Repeat("segment/", 35)
	plan := &runtime.Plan{
		Steps: []*runtime.PlanStep{
			{
				Address:  "resource.core.thing.same-prefix",
				Kind:     runtime.NodeResource,
				Decision: runtime.DecisionUpdate,
				Inputs: map[string]any{
					"body": prefix + "new-tail",
				},
				PriorInputs: map[string]any{
					"body": prefix + "old-tail",
				},
				PriorOutputs: map[string]any{
					"observed": prefix + "prior-drift",
				},
				ObservedOutputs: map[string]any{
					"observed": prefix + "after-drift",
				},
			},
		},
	}

	var out bytes.Buffer
	printPlanWithOptions(&out, plan, planRenderOptions{})
	got := out.String()
	require.Contains(t, got, "Drift detected (1):")
	require.Contains(t, got, "(difference beyond cutoff)")
	require.Contains(t, got, "Pass --full to show complete values.")
	require.NotContains(t, got, "new-tail")
	require.NotContains(t, got, "after-drift")

	var fullOut bytes.Buffer
	printPlanWithOptions(&fullOut, plan, planRenderOptions{full: true})
	gotFull := fullOut.String()
	require.Contains(t, gotFull, "old-tail' -> '")
	require.Contains(t, gotFull, "new-tail'")
	require.Contains(t, gotFull, "prior-drift' -> '")
	require.Contains(t, gotFull, "after-drift'")
	require.NotContains(t, gotFull, "difference beyond cutoff")
	require.NotContains(t, gotFull, "Pass --full")
}

func TestPlanCommandFullFlag(t *testing.T) {
	info, stackPath := setupCommandWorkspace(t)
	longWord := strings.Repeat("alpha-", 45) + "tail"
	stackContent := "stack: {\n  factory: {\n    inputs: {\n      message: '" +
		longWord +
		"'\n    }\n  }\n  state: local {\n    path: '.state'\n  }\n  encryption: noop {}\n}\n"
	require.NoError(t, os.WriteFile(stackPath, []byte(stackContent), 0o644))

	out, _, err := runFactoryCommand(
		info, "plan", "--allow-version-mismatch", "-c", stackPath,
	)
	require.NoError(t, err)
	require.Contains(t, out, "Pass --full to show complete values.")
	require.NotContains(t, out, "tail'")

	fullOut, _, err := runFactoryCommand(
		info, "plan", "--allow-version-mismatch", "--full", "-c", stackPath,
	)
	require.NoError(t, err)
	require.Contains(t, fullOut, longWord)
	require.NotContains(t, fullOut, "Pass --full")
}
