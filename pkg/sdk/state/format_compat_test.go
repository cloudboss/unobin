package state

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestDecodeLegacyV2SnapshotAdapter(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "v2_snapshot.json"))
	require.NoError(t, err)

	snap, err := DecodeSnapshot(raw)
	require.NoError(t, err)
	require.Equal(t, CurrentFormatVersion, snap.FormatVersion)
	require.Equal(t, LegacyFormatVersion, snap.ImportedFormatVersion)

	// Composite entry derives an independent scope entry with public arguments.
	require.Len(t, snap.Scopes, 1)
	scope := snap.FindScope("resource.app")
	require.NotNil(t, scope)
	require.Equal(t, "", scope.Parent)
	require.Equal(t, "resource", scope.Category)
	require.Equal(t, &Binding{
		Alias: "bundle", LibraryPath: "example.com/bundle", Export: "app",
	}, scope.Binding)
	args, err := scope.Arguments.PublicMap()
	require.NoError(t, err)
	require.Equal(t, map[string]any{"name": "web", "replicas": int64(3)}, args)
	require.False(t, scope.Arguments.ContainsTemporary())

	// Leaf configuration converts to a public projection without fabricating temporary markers.
	leaf := snap.Find("resource.app/resource.server")
	require.NotNil(t, leaf)
	require.NotNil(t, leaf.Configuration)
	require.False(t, leaf.Configuration.ContainsTemporary())
	cfgMap, err := leaf.Configuration.PublicMap()
	require.NoError(t, err)
	require.Equal(t, map[string]any{"region": "us-east-1", "retries": int64(2)}, cfgMap)

	// Re-encoding writes format 3 with scopes and tagged configuration projections.
	encoded, err := EncodeSnapshot(snap)
	require.NoError(t, err)
	require.Contains(t, string(encoded), `"format-version": 3`)
	require.Contains(t, string(encoded), `"scopes": [`)

	redecoded, err := DecodeSnapshot(encoded)
	require.NoError(t, err)
	require.Equal(t, 0, redecoded.ImportedFormatVersion)
	require.Equal(t, snap.Scopes, redecoded.Scopes)
	require.Equal(t, snap.Entries, redecoded.Entries)
}

func TestSnapshotScopeCatalogValidation(t *testing.T) {
	baseScope := func(addr, parent string) *Scope {
		return &Scope{
			Address:  addr,
			Parent:   parent,
			Category: "resource",
			Binding:  &Binding{Alias: "bundle", LibraryPath: "example.com/bundle", Export: "app"},
			Arguments: &Projection{
				Kind: ProjectionObject,
				Members: map[string]Projection{
					"name":  {Kind: ProjectionKnown, Type: "string", Value: "web"},
					"token": {Kind: ProjectionTemporary},
				},
			},
		}
	}
	baseLeaf := func(addr string) *Entry {
		return &Entry{
			Address:   addr,
			Category:  "resource",
			Composite: false,
			Binding:   &Binding{Alias: "cloud", LibraryPath: "example.com/cloud", Export: "vm"},
			Configuration: &Projection{
				Kind: ProjectionObject,
				Members: map[string]Projection{
					"region": {Kind: ProjectionKnown, Type: "string", Value: "east"},
					"token":  {Kind: ProjectionTemporary},
				},
			},
		}
	}
	makeSnap := func(scopes []*Scope, entries []*Entry) *Snapshot {
		return &Snapshot{
			FormatVersion: CurrentFormatVersion,
			Factory:       FactoryInfo{Name: "app", Version: "v1", ContentRevision: "r1"},
			Stack:         "dev",
			GeneratedAt:   time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC),
			Scopes:        scopes,
			Entries:       entries,
		}
	}

	t.Run("unsaved composite scope supports nested child without composite entry", func(t *testing.T) {
		snap := makeSnap(
			[]*Scope{baseScope("data-source.ctx", "")},
			[]*Entry{baseLeaf("data-source.ctx/resource.vm")},
		)
		snap.Scopes[0].Category = "data-source"
		encoded, err := EncodeSnapshot(snap)
		require.NoError(t, err)
		require.NotContains(t, string(encoded), "secret")
		decoded, err := DecodeSnapshot(encoded)
		require.NoError(t, err)
		require.Equal(t, snap, decoded)
	})

	t.Run("nested scope requires parent scope in catalog", func(t *testing.T) {
		snap := makeSnap(
			[]*Scope{baseScope("resource.outer/resource.inner", "resource.outer")},
			nil,
		)
		require.ErrorContains(t, snap.Validate(), "missing parent scope")
	})

	t.Run("scope parent must match address parent", func(t *testing.T) {
		snap := makeSnap(
			[]*Scope{baseScope("resource.outer", "resource.wrong")},
			nil,
		)
		require.ErrorContains(t, snap.Validate(), "parent is")
	})

	t.Run("duplicate scope address rejected", func(t *testing.T) {
		snap := makeSnap(
			[]*Scope{baseScope("resource.outer", ""), baseScope("resource.outer", "")},
			nil,
		)
		require.ErrorContains(t, snap.Validate(), "duplicate scope")
	})

	t.Run("nested entry without enclosing scope or composite entry rejected", func(t *testing.T) {
		snap := makeSnap(nil, []*Entry{baseLeaf("resource.missing/resource.vm")})
		require.ErrorContains(t, snap.Validate(), "missing enclosing scope")
	})

	t.Run("pending projection rejected in scope arguments and entry config", func(t *testing.T) {
		pending := &Projection{
			Kind: ProjectionObject,
			Members: map[string]Projection{
				"region": {Kind: ProjectionPending, Allowed: []Classification{ClassificationPublic}},
			},
		}
		sc := baseScope("resource.outer", "")
		sc.Arguments = pending
		require.ErrorContains(t, makeSnap([]*Scope{sc}, nil).Validate(), "pending")

		leaf := baseLeaf("resource.vm")
		leaf.Configuration = pending
		require.ErrorContains(t, makeSnap(nil, []*Entry{leaf}).Validate(), "pending")
	})

	t.Run("empty or self dependency rejected", func(t *testing.T) {
		leaf := baseLeaf("resource.vm")
		leaf.DependsOn = []string{""}
		require.ErrorContains(t, makeSnap(nil, []*Entry{leaf}).Validate(), "empty dependency")

		leaf.DependsOn = []string{"resource.vm"}
		require.ErrorContains(t, makeSnap(nil, []*Entry{leaf}).Validate(), "depend on itself")
	})
}
