package local

import (
	"encoding/base64"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/sdk/cfg"
	sdkencrypt "github.com/cloudboss/unobin/pkg/sdk/encrypt"
)

func TestTypesProvideLocalEncryption(t *testing.T) {
	t.Setenv("UB_LOCAL_TYPE_TEST_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	types := Types()
	require.Len(t, types, 2)
	require.Equal(t, "env-key", types[0].Name)
	require.Equal(t, "noop", types[1].Name)
	config, err := cfg.Decode(types[0].Configuration, map[string]any{
		"env-var": "UB_LOCAL_TYPE_TEST_KEY",
	})
	require.NoError(t, err)
	for i, registered := range types {
		t.Run(registered.Name, func(t *testing.T) {
			var configuration any
			if i == 0 {
				configuration = config
			}
			encrypter, err := registered.New(t.Context(), configuration, nil)
			require.NoError(t, err)
			plaintext := []byte("local state")
			sealed, err := encrypter.Encrypt(t.Context(), plaintext)
			require.NoError(t, err)
			opened, err := encrypter.Decrypt(t.Context(), sealed)
			require.NoError(t, err)
			require.Equal(t, plaintext, opened)
			want := sdkencrypt.Description{KeySource: registered.Name}
			if i == 0 {
				want.Config = map[string]any{"env-var": "UB_LOCAL_TYPE_TEST_KEY"}
			}
			require.Equal(t, want, encrypter.Describe())
		})
	}
}

func TestNewEnvKeyRejectsEmptyEnvVar(t *testing.T) {
	_, err := NewEnvKey("")
	require.Error(t, err)
	require.Contains(t, err.Error(), "env-var is required")

	_, err = NewEnvKey("   ")
	require.Error(t, err)
	require.Contains(t, err.Error(), "env-var is required")
}

func TestNewEnvKeyValidationErrors(t *testing.T) {
	t.Run("wrong config type", func(t *testing.T) {
		types := Types()
		_, err := types[0].New(t.Context(), nil, nil)
		require.Error(t, err)
		require.Contains(t, err.Error(), "missing or wrong configuration")

		_, err = types[0].New(t.Context(), "not-a-config", nil)
		require.Error(t, err)
		require.Contains(t, err.Error(), "missing or wrong configuration")
	})

	t.Run("unset env var", func(t *testing.T) {
		t.Setenv("UB_TEST_UNSET_KEY", "")
		_, err := NewEnvKey("UB_TEST_UNSET_KEY")
		require.Error(t, err)
		require.Contains(t, err.Error(), "is not set")
	})

	t.Run("invalid base64", func(t *testing.T) {
		t.Setenv("UB_TEST_BAD_B64", "%%%not-base64%%%")
		_, err := NewEnvKey("UB_TEST_BAD_B64")
		require.Error(t, err)
		require.Contains(t, err.Error(), "is not valid base64")
	})

	t.Run("wrong decoded key length", func(t *testing.T) {
		for _, size := range []int{16, 31, 33} {
			t.Setenv("UB_TEST_BAD_LEN", base64.StdEncoding.EncodeToString(make([]byte, size)))
			_, err := NewEnvKey("UB_TEST_BAD_LEN")
			require.Error(t, err)
			require.Contains(t, err.Error(), "want 32")
		}
	})
}

func TestEnvKeyTamperTruncationAndKeyIsolation(t *testing.T) {
	keyA := make([]byte, 32)
	keyB := make([]byte, 32)
	keyB[0] = 1
	t.Setenv("UB_TEST_KEY_A", base64.StdEncoding.EncodeToString(keyA))
	t.Setenv("UB_TEST_KEY_B", base64.StdEncoding.EncodeToString(keyB))

	encA, err := NewEnvKey("UB_TEST_KEY_A")
	require.NoError(t, err)
	encB, err := NewEnvKey("UB_TEST_KEY_B")
	require.NoError(t, err)

	plain := []byte("sensitive snapshot bytes")
	ct1, err := encA.Encrypt(t.Context(), plain)
	require.NoError(t, err)
	ct2, err := encA.Encrypt(t.Context(), plain)
	require.NoError(t, err)
	require.NotEqual(t, ct1, ct2, "fresh random nonces must yield distinct ciphertexts")

	// Empty plaintext decrypts cleanly.
	emptyCT, err := encA.Encrypt(t.Context(), nil)
	require.NoError(t, err)
	emptyPlain, err := encA.Decrypt(t.Context(), emptyCT)
	require.NoError(t, err)
	require.Empty(t, emptyPlain)

	// Truncated ciphertext shorter than the GCM nonce fails.
	_, err = encA.Decrypt(t.Context(), ct1[:4])
	require.Error(t, err)
	require.Contains(t, err.Error(), "shorter than nonce")

	// Tampering with ciphertext or auth tag fails.
	tampered := append([]byte(nil), ct1...)
	tampered[len(tampered)-1] ^= 0xff
	_, err = encA.Decrypt(t.Context(), tampered)
	require.Error(t, err)

	// Decrypting with a different key fails.
	_, err = encB.Decrypt(t.Context(), ct1)
	require.Error(t, err)
}
