package state

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/sdk/encrypt"
)

func TestCompareProjectionsRejectsAbsentForUntypedPending(t *testing.T) {
	planned := Projection{
		Kind:    ProjectionPending,
		Allowed: []Classification{ClassificationPublic},
	}
	actual := Projection{Kind: ProjectionAbsent}
	assert.Error(t, CompareProjections(planned, actual))
}

func TestProjectPublicDetectsSubsliceCycle(t *testing.T) {
	s := make([]any, 2)
	s[0] = s[:1]
	_, err := ProjectPublic(s)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cycle")
}

func TestSealAndOpenRejectNilEncrypter(t *testing.T) {
	_, err := Seal(t.Context(), []byte("hi"), PayloadTypeState, nil)
	require.Error(t, err)

	_, err = Open(
		t.Context(),
		[]byte(`{"envelope-version":1,"payload-type":"state","ciphertext":""}`),
		PayloadTypeState,
		func(context.Context, *Ref) (encrypt.Encrypter, error) {
			return nil, nil
		},
	)
	require.Error(t, err)
}

func TestParseRevisionRejectsPlusSignSuffix(t *testing.T) {
	p := parseRevision("2026-01-02T03:04:05Z_+1")
	assert.False(t, p.valid)
}

func TestSnapshotNilEntrySafety(t *testing.T) {
	snap := &Snapshot{
		Entries: []*Entry{nil, {Address: "resource.a"}},
		Scopes:  []*Scope{nil, {Address: "resource.s"}},
	}
	assert.NotNil(t, snap.Find("resource.a"))
	assert.NotNil(t, snap.FindScope("resource.s"))
	assert.NotPanics(t, func() {
		snap.UpsertScope(&Scope{Address: "resource.b"})
	})
}
