package state

import (
	"encoding/json"
	"math"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/asset"
)

func TestProjectionJSONEncodingAndDecoding(t *testing.T) {
	negZero := math.Copysign(0, -1)
	original := Projection{
		Kind: ProjectionObject,
		Members: map[string]Projection{
			"null":     {Kind: ProjectionKnown, Type: "null", Value: nil},
			"bool":     {Kind: ProjectionKnown, Type: "boolean", Value: true},
			"string":   {Kind: ProjectionKnown, Type: "string", Value: "east"},
			"int":      {Kind: ProjectionKnown, Type: "integer", Value: int64(9007199254740993)},
			"float":    {Kind: ProjectionKnown, Type: "number", Value: float64(2.5)},
			"neg-zero": {Kind: ProjectionKnown, Type: "number", Value: negZero},
			"bytes":    {Kind: ProjectionKnown, Type: "bytes", Value: []byte{0x01, 0x02}},
			"path":     {Kind: ProjectionKnown, Type: "asset-path", Value: asset.PathRef("p")},
			"content": {
				Kind: ProjectionKnown, Type: "asset-content", Value: asset.ContentRef("c"),
			},
			"asset": {
				Kind: ProjectionKnown,
				Type: "asset",
				Value: asset.Value{
					Path: "p", Content: "c", ContentSHA256: "abc", Mode: "0644",
				},
			},
			"absent":    {Kind: ProjectionAbsent},
			"temporary": {Kind: ProjectionTemporary},
			"list": {
				Kind: ProjectionList,
				Items: []Projection{
					{Kind: ProjectionKnown, Type: "string", Value: "item"},
					{Kind: ProjectionTemporary},
				},
			},
			"pending": {
				Kind: ProjectionPending,
				Type: "string",
				Prerequisites: []Prerequisite{{
					Address: "resource.app.id", View: "desired", Generation: 2,
				}},
				Allowed: []Classification{ClassificationPublic, ClassificationTemporary},
			},
		},
	}

	encoded, err := json.Marshal(original)
	require.NoError(t, err)

	var decoded Projection
	require.NoError(t, json.Unmarshal(encoded, &decoded))
	require.Equal(t, original, decoded)
	require.True(t, math.Signbit(decoded.Members["neg-zero"].Value.(float64)))
}

func TestProjectionStrictDecodingRejectsMalformedInput(t *testing.T) {
	tests := []struct {
		name string
		raw  string
	}{
		{name: "not object", raw: `[]`},
		{name: "unknown kind", raw: `{"kind":"other"}`},
		{name: "unknown field", raw: `{"kind":"temporary","extra":1}`},
		{name: "wrong case kind key", raw: `{"Kind":"temporary"}`},
		{name: "duplicate key", raw: `{"kind":"temporary","kind":"temporary"}`},
		{name: "temporary with value", raw: `{"kind":"temporary","value":"x"}`},
		{name: "float for integer", raw: `{"kind":"known","type":"integer","value":1.5}`},
		{name: "exponent for integer", raw: `{"kind":"known","type":"integer","value":1e5}`},
		{name: "null for string", raw: `{"kind":"known","type":"string","value":null}`},
		{
			name: "wrong case prerequisite key",
			raw: `{"kind":"pending","allowed":["public"],` +
				`"prerequisites":[{"ADDRESS":"resource.a"}]}`,
		},
		{
			name: "unknown prerequisite key",
			raw: `{"kind":"pending","allowed":["public"],` +
				`"prerequisites":[{"address":"resource.a","extra":1}]}`,
		},
		{
			name: "negative prerequisite generation",
			raw: `{"kind":"pending","allowed":["public"],` +
				`"prerequisites":[{"address":"resource.a","generation":-1}]}`,
		},
		{
			name: "wrong case asset field",
			raw: `{"kind":"known","type":"asset",` +
				`"value":{"PATH":"p","content":"c","content-sha256":"s","mode":"0644"}}`,
		},
		{
			name: "unknown asset field",
			raw:  `{"kind":"known","type":"asset","value":{"path":"p","extra":"x"}}`,
		},
		{
			name: "duplicate pending classification",
			raw:  `{"kind":"pending","allowed":["public","public"]}`,
		},
		{
			name: "empty pending allowed",
			raw:  `{"kind":"pending","allowed":[]}`,
		},
		{
			name: "duplicate prerequisite",
			raw: `{"kind":"pending","allowed":["public"],` +
				`"prerequisites":[{"address":"a"},{"address":"a"}]}`,
		},
		{
			name: "invalid utf8",
			raw:  "{\"kind\":\"known\",\"type\":\"string\",\"value\":\"\xff\"}",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var p Projection
			require.Error(t, json.Unmarshal([]byte(tt.raw), &p))
		})
	}
}

func TestProjectionLimitsAndDeepLinearCodec(t *testing.T) {
	// Depth 64 must succeed cleanly and decode in linear time.
	deep := Projection{Kind: ProjectionKnown, Type: "string", Value: "leaf"}
	for range MaxProjectionDepth {
		deep = Projection{Kind: ProjectionObject, Members: map[string]Projection{"next": deep}}
	}
	require.NoError(t, deep.Validate())
	encoded, err := json.Marshal(deep)
	require.NoError(t, err)
	var decoded Projection
	require.NoError(t, json.Unmarshal(encoded, &decoded))
	require.Equal(t, deep, decoded)

	// Depth 65 must fail validation and decoding.
	tooDeep := Projection{Kind: ProjectionObject, Members: map[string]Projection{"next": deep}}
	require.Error(t, tooDeep.Validate())
	tooDeepJSON := strings.Repeat(`{"kind":"object","members":{"a":`, MaxProjectionDepth+1) +
		`{"kind":"known","type":"null","value":null}` +
		strings.Repeat(`}}`, MaxProjectionDepth+1)
	var out Projection
	require.Error(t, json.Unmarshal([]byte(tooDeepJSON), &out))

	// Node budget limit.
	items := make([]Projection, MaxProjectionNodes)
	for i := range items {
		items[i] = Projection{Kind: ProjectionTemporary}
	}
	tooMany := Projection{Kind: ProjectionList, Items: items}
	require.Error(t, tooMany.Validate())
}

func TestCompareProjections(t *testing.T) {
	pubStr := func(s string) Projection {
		return Projection{Kind: ProjectionKnown, Type: "string", Value: s}
	}
	temp := Projection{Kind: ProjectionTemporary}
	pendingPub := Projection{
		Kind:    ProjectionPending,
		Allowed: []Classification{ClassificationPublic},
	}
	pendingBoth := Projection{
		Kind:    ProjectionPending,
		Allowed: []Classification{ClassificationPublic, ClassificationTemporary},
	}
	pendingTempOnly := Projection{
		Kind:    ProjectionPending,
		Allowed: []Classification{ClassificationTemporary},
	}

	tests := []struct {
		name    string
		planned Projection
		actual  Projection
		wantErr string
	}{
		{
			name: "matching object with public and temporary siblings",
			planned: Projection{
				Kind:    ProjectionObject,
				Members: map[string]Projection{"region": pubStr("east"), "token": temp},
			},
			actual: Projection{
				Kind:    ProjectionObject,
				Members: map[string]Projection{"region": pubStr("east"), "token": temp},
			},
		},
		{
			name: "public sibling drift rejected",
			planned: Projection{
				Kind:    ProjectionObject,
				Members: map[string]Projection{"region": pubStr("east"), "token": temp},
			},
			actual: Projection{
				Kind:    ProjectionObject,
				Members: map[string]Projection{"region": pubStr("west"), "token": temp},
			},
			wantErr: "public value changed",
		},
		{
			name:    "negative zero vs positive zero rejected",
			planned: Projection{Kind: ProjectionKnown, Type: "number", Value: float64(0)},
			actual: Projection{
				Kind: ProjectionKnown, Type: "number", Value: math.Copysign(0, -1),
			},
			wantErr: "public value changed",
		},
		{
			name:    "pending rejects top-level pending actual",
			planned: pendingBoth,
			actual:  pendingPub,
			wantErr: "value is still pending",
		},
		{
			name:    "pending rejects nested pending actual",
			planned: pendingBoth,
			actual: Projection{
				Kind:    ProjectionObject,
				Members: map[string]Projection{"inner": pendingPub},
			},
			wantErr: "value is still pending",
		},
		{
			name:    "public-only pending rejects nested temporary actual",
			planned: pendingPub,
			actual: Projection{
				Kind:    ProjectionObject,
				Members: map[string]Projection{"region": pubStr("east"), "token": temp},
			},
			wantErr: "persistence classification changed",
		},
		{
			name:    "public-or-temporary pending accepts nested temporary actual",
			planned: pendingBoth,
			actual: Projection{
				Kind:    ProjectionObject,
				Members: map[string]Projection{"region": pubStr("east"), "token": temp},
			},
		},
		{
			name:    "temporary-only pending rejects purely public actual",
			planned: pendingTempOnly,
			actual:  pubStr("east"),
			wantErr: "persistence classification changed",
		},
		{
			name: "typed public pending rejects wrong actual type",
			planned: Projection{
				Kind:    ProjectionPending,
				Type:    "string",
				Allowed: []Classification{ClassificationPublic},
			},
			actual:  Projection{Kind: ProjectionKnown, Type: "integer", Value: int64(5)},
			wantErr: "public type changed",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CompareProjections(tt.planned, tt.actual)
			if tt.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tt.wantErr)
			}
		})
	}
}

func TestProjectPublicAndPublicValue(t *testing.T) {
	input := map[string]any{
		"region": "east",
		"count":  int64(3),
		"items":  []any{"a", nil},
	}
	projected, err := ProjectPublic(input)
	require.NoError(t, err)
	require.Equal(t, ProjectionObject, projected.Kind)

	projected.Members["token"] = Projection{Kind: ProjectionTemporary}
	projected.Members["missing"] = Projection{Kind: ProjectionAbsent}

	public, err := projected.PublicValue()
	require.NoError(t, err)
	require.Equal(t, map[string]any{
		"region": "east",
		"count":  int64(3),
		"items":  []any{"a", nil},
	}, public)

	cyclic := map[string]any{}
	cyclic["self"] = cyclic
	_, err = ProjectPublic(cyclic)
	require.ErrorContains(t, err, "cycle")

	_, err = ProjectPublic(math.NaN())
	require.Error(t, err)
}
