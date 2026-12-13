package encrypters

import (
	"encoding/base64"
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/lang"
	sdkencrypt "github.com/cloudboss/unobin/pkg/sdk/encrypt"
)

func TestEncryptersRegistersEnvKey(t *testing.T) {
	et, ok := Encrypters()["env-key"]
	require.True(t, ok, "expected an env-key encrypter")
	require.NotNil(t, et.Configuration)
	assert.Equal(t, "env-key", et.Name)
}

func TestEncryptersRegistersNoop(t *testing.T) {
	et, ok := Encrypters()["noop"]
	require.True(t, ok, "expected a noop encrypter")
	require.Nil(t, et.Configuration, "noop takes no configuration")

	enc, err := et.New(t.Context(), nil, nil)
	require.NoError(t, err)
	ciphertext, err := enc.Encrypt(t.Context(), []byte("secret"))
	require.NoError(t, err)
	assert.Equal(t, []byte("secret"), ciphertext, "noop leaves plaintext unchanged")
}

func TestEncryptersRegistersKMS(t *testing.T) {
	et, ok := Encrypters()["kms"]
	require.True(t, ok, "expected a kms encrypter")
	require.NotNil(t, et.Configuration)
	assert.Equal(t, "kms", et.Name)
}

func TestEncryptersRegistersGCPKMS(t *testing.T) {
	et, ok := Encrypters()["gcp-kms"]
	require.True(t, ok, "expected a gcp-kms encrypter")
	require.NotNil(t, et.Configuration)
	assert.Equal(t, "gcp-kms", et.Name)
}

func TestNewEnvKeyAcceptsPlainConfig(t *testing.T) {
	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	t.Setenv("UB_STATE_KEY", key)

	enc, err := Encrypters()[EnvKeyName].New(t.Context(), &EnvKeyConfig{EnvVar: "UB_STATE_KEY"}, nil)
	require.NoError(t, err)
	assert.NotNil(t, enc)
}

// The decoder maps Go fields to UB keys with PascalToKebab and no tag
// override, so every exported field must kebab to exactly the
// operator-facing name.
func TestKMSConfigKebabNames(t *testing.T) {
	assert.Equal(t, []string{"key-id", "aws"}, kebabFieldNames[KMSConfig]())
}

func TestGCPKMSConfigKebabNames(t *testing.T) {
	assert.Equal(t, []string{"key-id", "gcp"}, kebabFieldNames[GCPKMSConfig]())
}

func TestConfigKeyConstantsMatchSchemas(t *testing.T) {
	assert.Contains(t, kebabFieldNames[KMSConfig](), sdkencrypt.ConfigKeyID)
	assert.Contains(t, kebabFieldNames[GCPKMSConfig](), sdkencrypt.ConfigKeyID)
	assert.Contains(t, kebabFieldNames[EnvKeyConfig](), sdkencrypt.ConfigEnvVar)
}

func kebabFieldNames[T any]() []string {
	var names []string
	for f := range reflect.TypeFor[T]().Fields() {
		names = append(names, lang.PascalToKebab(f.Name))
	}
	return names
}

func TestNewKMSEncrypterRequiresKeyID(t *testing.T) {
	_, err := newKMSEncrypter(t.Context(), &KMSConfig{}, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "key-id is required")
}

func TestNewKMSEncrypterRejectsWrongConfigType(t *testing.T) {
	_, err := newKMSEncrypter(t.Context(), &EnvKeyConfig{}, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "missing or wrong configuration")
}

func TestNewGCPKMSEncrypterRequiresKeyID(t *testing.T) {
	_, err := newGCPKMSEncrypter(t.Context(), &GCPKMSConfig{}, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "key-id is required")
}

func TestNewGCPKMSEncrypterRejectsWrongConfigType(t *testing.T) {
	_, err := newGCPKMSEncrypter(t.Context(), &EnvKeyConfig{}, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "missing or wrong configuration")
}
