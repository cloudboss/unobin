package runtime

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/sdk/encrypt"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

// reversingEncrypter is a deterministic toy encrypter for envelope
// tests. It reverses the input bytes; round-tripping recovers the
// original. The body is observably non-JSON so the envelope's
// plaintext/ciphertext distinction is testable.
type reversingEncrypter struct{}

func (reversingEncrypter) Encrypt(_ context.Context, b []byte) ([]byte, error) {
	return reverse(b), nil
}

func (reversingEncrypter) Decrypt(_ context.Context, b []byte) ([]byte, error) {
	return reverse(b), nil
}
func (reversingEncrypter) Describe() encrypt.Description {
	return encrypt.Description{
		KeySource: "reversing",
		Config:    map[string]any{"direction": "backward"},
	}
}

func reverse(b []byte) []byte {
	out := make([]byte, len(b))
	for i, x := range b {
		out[len(b)-1-i] = x
	}
	return out
}

func samplePlan() *Plan {
	return &Plan{
		Factory: state.FactoryInfo{Name: "demo", Version: "v0.1.0", ContentRevision: "abc"},
		Stack:   "default",
	}
}

func TestSealPlanOpenPlanRoundTrip(t *testing.T) {
	sealed, err := SealPlan(t.Context(), samplePlan(), reversingEncrypter{})
	require.NoError(t, err)

	pf, err := OpenPlan(
		t.Context(), sealed,
		func(_ context.Context, ref *StateRef) (encrypt.Encrypter, error) {
			require.NotNil(t, ref, "envelope should include the encrypter ref")
			assert.Equal(t, "reversing", ref.Name)
			assert.Equal(t, "backward", ref.Body["direction"])
			return reversingEncrypter{}, nil
		},
	)
	require.NoError(t, err)
	require.Equal(t, "demo", pf.Factory.Name)
	require.Equal(t, "default", pf.Stack)
	require.Equal(t, PlanFormatVersion, pf.FormatVersion)
}

func TestSealPlanRecordsEncrypterDescription(t *testing.T) {
	sealed, err := SealPlan(t.Context(), samplePlan(), reversingEncrypter{})
	require.NoError(t, err)
	var env state.Envelope
	require.NoError(t, json.Unmarshal(sealed, &env))
	require.Equal(t, state.PayloadTypePlan, env.PayloadType)
	require.NotNil(t, env.Encrypter)
	require.Equal(t, "reversing", env.Encrypter.Name)
	require.Equal(t, map[string]any{"direction": "backward"}, env.Encrypter.Body)
}

func TestOpenPlanRejectsUnknownEnvelopeVersion(t *testing.T) {
	env := state.Envelope{EnvelopeVersion: 99, Ciphertext: []byte("ignored")}
	body, err := json.Marshal(env)
	require.NoError(t, err)
	_, err = OpenPlan(
		t.Context(), body,
		func(context.Context, *StateRef) (encrypt.Encrypter, error) {
			return reversingEncrypter{}, nil
		},
	)
	require.Error(t, err)
	require.Contains(t, err.Error(), "envelope-version 99")
}
