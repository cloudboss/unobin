package state

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func sampleSnapshot() *Snapshot {
	return &Snapshot{
		FormatVersion: CurrentFormatVersion,
		Factory: FactoryInfo{
			Name:            "cluster-deploy",
			Version:         "v2.0.3",
			ContentRevision: "abc123def456",
		},
		Stack:       "prod-east-alpha",
		GeneratedAt: time.Date(2026, 4, 30, 12, 0, 0, 0, time.UTC),
		Entries: []*Entry{
			{
				Address:       "resource.main",
				Composite:     false,
				Category:      "resource",
				Binding:       &Binding{Alias: "aws", LibraryPath: "example.com/aws", Export: "vpc"},
				SchemaVersion: 1,
				Inputs:        map[string]any{"cidr-block": "10.0.0.0/16"},
				Outputs:       map[string]any{"id": "vpc-abc"},
				Configuration: &Projection{
					Kind: ProjectionObject,
					Members: map[string]Projection{
						"region": {Kind: ProjectionKnown, Type: "string", Value: "us-east-1"},
					},
				},
			},
			{
				Address:   "resource.web",
				Composite: true,
				Category:  "resource",
				Binding:   &Binding{Alias: "net", LibraryPath: "example.com/net", Export: "cluster"},
				Inputs:    map[string]any{"name": "web", "size": int64(5)},
				Outputs:   map[string]any{"arn": "arn:..."},
				DependsOn: []string{"resource.main"},
			},
		},
	}
}

func TestSnapshotRoundTrip(t *testing.T) {
	in := sampleSnapshot()
	b, err := EncodeSnapshot(in)
	require.NoError(t, err)

	out, err := DecodeSnapshot(b)
	require.NoError(t, err)
	require.Equal(t, in, out)
}

func TestSnapshotPreservesLargeIntegers(t *testing.T) {
	const size int64 = 9007199254740993
	entry := sampleSnapshot().Entries[0]
	entry.Inputs = map[string]any{"object": map[string]any{
		"sizes": []any{size, -size, int64(math.MaxInt64), int64(math.MinInt64)},
	}}
	entry.Configuration = &Projection{
		Kind: ProjectionObject,
		Members: map[string]Projection{
			"generation": {Kind: ProjectionKnown, Type: "integer", Value: size},
		},
	}
	entry.Outputs = map[string]any{"size": size, "ratio": 0.25}
	snapshot := sampleSnapshot()
	snapshot.Entries = []*Entry{entry}
	snapshot.Outputs = map[string]any{"size": size}

	body, err := EncodeSnapshot(snapshot)
	require.NoError(t, err)
	loaded, err := DecodeSnapshot(body)
	require.NoError(t, err)
	require.Equal(t, snapshot, loaded)
}

func TestSnapshotEncodeStable(t *testing.T) {
	in := sampleSnapshot()
	a, err := EncodeSnapshot(in)
	require.NoError(t, err)
	b, err := EncodeSnapshot(in)
	require.NoError(t, err)
	require.Equal(t, string(a), string(b))
}

func TestSnapshotFind(t *testing.T) {
	s := sampleSnapshot()
	e := s.Find("resource.main")
	require.NotNil(t, e)
	require.Equal(t, "resource", e.Category)

	require.Nil(t, s.Find("resource.no-such-thing"))
}

func TestSnapshotRejectsBadFormatVersion(t *testing.T) {
	b := []byte(`{"format-version": 99, "factory": {"name": "x"}, "entries": []}`)
	_, err := DecodeSnapshot(b)
	require.Error(t, err)
	require.Contains(t, err.Error(), "unsupported format-version")
	require.Contains(t, err.Error(), "recreate the state")
}

func TestSnapshotRejectsLeafWithoutCategory(t *testing.T) {
	s := sampleSnapshot()
	s.Entries[0].Category = ""
	_, err := EncodeSnapshot(s)
	require.Error(t, err)
	require.Contains(t, err.Error(), "missing category")
}

func TestSnapshotRejectsLibraryCallWithoutBinding(t *testing.T) {
	s := sampleSnapshot()
	s.Entries[1].Binding = nil
	_, err := EncodeSnapshot(s)
	require.Error(t, err)
	require.Contains(t, err.Error(), "binding missing")
}

func TestSnapshotRejectsUnknownCategory(t *testing.T) {
	s := sampleSnapshot()
	s.Entries[0].Category = "weird"
	_, err := EncodeSnapshot(s)
	require.Error(t, err)
	require.Contains(t, err.Error(), `has category "weird"`)
}

func TestSnapshotRejectsNodeKindJSON(t *testing.T) {
	body := []byte(`{
  "format-version": 2,
  "factory": { "name": "cluster" },
  "stack": "prod",
  "generated-at": "2026-05-01T00:00:00Z",
  "entries": [
    {
      "address": "resource.main",
      "composite": false,
      "node-kind": "resource",
      "binding": { "alias": "aws", "library-path": "example.com/aws", "kind": "vpc" }
    }
  ]
}`)

	_, err := DecodeSnapshot(body)
	require.Error(t, err)
	require.Contains(t, err.Error(), "missing category")
}

func TestSnapshotRejectsDuplicateAddresses(t *testing.T) {
	s := sampleSnapshot()
	s.Entries = append(s.Entries, &Entry{
		Address:   "resource.main",
		Composite: false,
		Category:  "resource",
		Binding:   &Binding{Alias: "aws", LibraryPath: "example.com/aws", Export: "vpc"},
	})
	_, err := EncodeSnapshot(s)
	require.Error(t, err)
	require.Contains(t, err.Error(), "duplicate address")
}

func TestSnapshotRejectsMissingAddress(t *testing.T) {
	s := sampleSnapshot()
	s.Entries[0].Address = ""
	_, err := EncodeSnapshot(s)
	require.Error(t, err)
	require.Contains(t, err.Error(), "missing address")
}

func TestNewSnapshotInitializes(t *testing.T) {
	s := NewSnapshot(FactoryInfo{Name: "x"}, "prod")
	require.Equal(t, CurrentFormatVersion, s.FormatVersion)
	require.Equal(t, "prod", s.Stack)
	require.False(t, s.GeneratedAt.IsZero())
	require.Empty(t, s.Entries)
}

func TestSnapshotJSONShape(t *testing.T) {
	s := sampleSnapshot()
	b, err := EncodeSnapshot(s)
	require.NoError(t, err)
	out := string(b)
	require.True(t, strings.HasSuffix(out, "\n"))
	require.Contains(t, out, `"format-version": 3`)
	require.Contains(t, out, `"address": "resource.main"`)
	require.Contains(t, out, `"composite": false`)
	require.Contains(t, out, `"composite": true`)
	require.NotContains(t, out, `"entry-kind"`)
	require.Contains(t, out, `"category": "resource"`)
	require.Contains(t, out, `"binding": {`)
	require.Contains(t, out, `"alias": "aws"`)
	require.Contains(t, out, `"library-path": "example.com/aws"`)
	require.Contains(t, out, `"kind": "vpc"`)
	require.Contains(t, out, `"configuration": {`)
	require.Contains(t, out, `"region": {`)
	require.Contains(t, out, `"value": "us-east-1"`)
	require.NotContains(t, out, `"node-kind":`)
	require.NotContains(t, out, `"selector":`)
	require.NotContains(t, out, `"export":`)
	require.NotContains(t, out, `"kind": "resource"`)
	require.NotContains(t, out, `"library-type"`)
}

func TestSnapshotActionEntry(t *testing.T) {
	snap := &Snapshot{
		FormatVersion: CurrentFormatVersion,
		Factory:       FactoryInfo{Name: "x", Version: "v1", ContentRevision: "abc"},
		Stack:         "prod",
		GeneratedAt:   time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC),
		Entries: []*Entry{
			{
				Address:     "action.smoke-test",
				Composite:   false,
				Category:    "action",
				Binding:     &Binding{Alias: "core", LibraryPath: "example.com/core", Export: "command"},
				TriggerHash: "sha256:deadbeef",
				Inputs:      map[string]any{"argv": []any{"true"}},
				Outputs:     map[string]any{"stdout": "", "exit-code": int64(0)},
			},
		},
	}
	b, err := EncodeSnapshot(snap)
	require.NoError(t, err)
	got, err := DecodeSnapshot(b)
	require.NoError(t, err)
	require.Equal(t, snap, got)
	require.Contains(t, string(b), `"trigger-hash": "sha256:deadbeef"`)
}

func TestSnapshotPersistsOutputs(t *testing.T) {
	snap := sampleSnapshot()
	snap.Outputs = map[string]any{"vpc-id": "vpc-abc", "size": int64(5)}

	b, err := EncodeSnapshot(snap)
	require.NoError(t, err)
	got, err := DecodeSnapshot(b)
	require.NoError(t, err)
	require.Equal(t, snap.Outputs, got.Outputs)
	require.Contains(t, string(b), `"outputs":`)
}

func TestSnapshotDataSourceEntry(t *testing.T) {
	snap := &Snapshot{
		FormatVersion: CurrentFormatVersion,
		Factory:       FactoryInfo{Name: "x", Version: "v1", ContentRevision: "abc"},
		Stack:         "prod",
		GeneratedAt:   time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC),
		Entries: []*Entry{
			{
				Address:   "data-source.image",
				Composite: false,
				Category:  "data-source",
				Binding:   &Binding{Alias: "aws", LibraryPath: "example.com/aws", Export: "ami"},
				Inputs:    map[string]any{"name": "ubuntu"},
				Outputs:   map[string]any{"id": "ami-abc"},
			},
		},
	}

	b, err := EncodeSnapshot(snap)
	require.NoError(t, err)
	got, err := DecodeSnapshot(b)
	require.NoError(t, err)
	require.Equal(t, snap, got)
	require.Contains(t, string(b), `"category": "data-source"`)
	require.Contains(t, string(b), `"composite": false`)
	require.NotContains(t, string(b), `"node-kind":`)
}

func TestSnapshotRejectsActionWithoutCategory(t *testing.T) {
	snap := &Snapshot{
		FormatVersion: CurrentFormatVersion,
		Factory:       FactoryInfo{Name: "x"},
		Stack:         "prod",
		GeneratedAt:   time.Now().UTC(),
		Entries: []*Entry{
			{
				Address:   "action.x",
				Composite: false,
				Binding:   &Binding{Alias: "core", LibraryPath: "example.com/core", Export: "command"},
			},
		},
	}
	_, err := EncodeSnapshot(snap)
	require.Error(t, err)
	require.Contains(t, err.Error(), "missing category")
}
