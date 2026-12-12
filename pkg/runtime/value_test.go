package runtime

import (
	"encoding/json"
	"math"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/asset"
	"github.com/cloudboss/unobin/pkg/lang"
)

func TestScopeReadKeepsInstanceValues(t *testing.T) {
	scope := &EvalContext{Resources: map[string]any{}}
	seed := func(key, name string) {
		err := seedScopeValue(scope, NodeResource, "resource.item", key, map[string]any{"name": name})
		require.NoError(t, err)
	}
	seed("a", "first")
	root := scope.valueRoots["resource"]
	before, err := navigateValue(root, "resource", []lang.DotSegment{{Name: "item"}}, scope)
	require.NoError(t, err)
	seed("b", "second")
	seed("a", "updated")
	original, err := before.display()
	require.NoError(t, err)
	current, err := scope.valueRoots["resource"].display()
	require.NoError(t, err)
	got, err := json.Marshal([]any{original, current})
	require.NoError(t, err)
	want, err := os.ReadFile("testdata/instance-values.json")
	require.NoError(t, err)
	require.JSONEq(t, string(want), string(got))
}

func TestEvaluatedValuesOwnTheirContents(t *testing.T) {
	rawBytes := []byte("original")
	child := map[string]any{"bytes": rawBytes}
	items := []any{child, nil}
	input := map[string]any{"items": items, "empty": map[string]any{}}

	value, err := newEvaluatedValue(input)
	require.NoError(t, err)

	rawBytes[0] = 'X'
	child["extra"] = "changed"
	items[1] = "changed"
	input["extra"] = "changed"

	want := map[string]any{
		"items": []any{map[string]any{"bytes": []byte("original")}, nil},
		"empty": map[string]any{},
	}
	actual, err := value.ordinary()
	require.NoError(t, err)
	require.Equal(t, want, actual)

	actual.(map[string]any)["items"].([]any)[0].(map[string]any)["bytes"].([]byte)[0] = 'Y'
	actual, err = value.ordinary()
	require.NoError(t, err)
	require.Equal(t, want, actual)
}

func TestEvaluatedValuesRejectCyclesAndPreserveScalars(t *testing.T) {
	object := map[string]any{}
	object["self"] = object
	list := make([]any, 1)
	list[0] = list
	for _, raw := range []any{object, list} {
		_, err := newEvaluatedValue(raw)
		require.ErrorContains(t, err, "cycles")
	}

	shared := map[string]any{"name": "shared"}
	dag, err := newEvaluatedValue([]any{shared, shared})
	require.NoError(t, err)
	ordinary, err := dag.ordinary()
	require.NoError(t, err)
	require.Equal(t, []any{shared, shared}, ordinary)

	for _, raw := range []any{
		nil, true, "text", int64(9007199254740993), float64(1.25),
		asset.PathRef("path"), asset.ContentRef("content"),
		asset.Value{Path: "path", Content: "content", ContentSHA256: "digest", Mode: "0644"},
	} {
		value, err := newEvaluatedValue(raw)
		require.NoError(t, err)
		got, err := value.ordinary()
		require.NoError(t, err)
		assert.Equal(t, raw, got)
	}

	negZero, err := newEvaluatedValue(math.Copysign(0, -1))
	require.NoError(t, err)
	gotZero, err := negZero.ordinary()
	require.NoError(t, err)
	require.True(t, math.Signbit(gotZero.(float64)))
}

func TestLiveEvaluatedValuesRejectJSONEncoding(t *testing.T) {
	value, err := newEvaluatedValue(map[string]any{"token": "private-value"})
	require.NoError(t, err)
	for _, target := range []any{value, *value, map[string]any{"value": value}} {
		body, err := json.Marshal(target)
		require.Error(t, err)
		require.NotContains(t, err.Error(), "private-value")
		require.Empty(t, body)
	}
}

func TestContainerAccessorsPropagateOrigins(t *testing.T) {
	origin := lookupOrigin{address: "data-source.session", binding: "example.lookup"}
	rawObj, err := newEvaluatedValue(map[string]any{"secret-key": "secret-val"})
	require.NoError(t, err)
	privateObj := rawObj.withOrigins(origin)

	member, ok := privateObj.member("secret-key")
	require.True(t, ok)
	require.Equal(t, []lookupOrigin{origin}, member.origins)

	entries, err := privateObj.entries()
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, []lookupOrigin{origin}, entries[0].key.origins)
	require.Equal(t, []lookupOrigin{origin}, entries[0].value.origins)

	rawList, err := newEvaluatedValue([]any{"secret-item"})
	require.NoError(t, err)
	privateList := rawList.withOrigins(origin)

	elem, ok := privateList.element(0)
	require.True(t, ok)
	require.Equal(t, []lookupOrigin{origin}, elem.origins)

	listEntries, err := privateList.entries()
	require.NoError(t, err)
	require.Len(t, listEntries, 1)
	require.Equal(t, []lookupOrigin{origin}, listEntries[0].key.origins)
	require.Equal(t, []lookupOrigin{origin}, listEntries[0].value.origins)
}
