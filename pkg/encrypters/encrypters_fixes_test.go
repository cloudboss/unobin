package encrypters

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestKMSDescribeDeepClonesAndDecryptRejectsEmptyKey(t *testing.T) {
	var called atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called.Store(true)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	nested := map[string]any{"region": "us-east-1"}
	cfg := map[string]any{"aws": nested}
	enc, err := NewKMS(testClient(t, srv.URL), "alias/test", cfg)
	require.NoError(t, err)

	nested["region"] = "mutated-caller"
	desc := enc.Describe()
	assert.Equal(t, "us-east-1", desc.Config["aws"].(map[string]any)["region"])

	desc.Config["aws"].(map[string]any)["region"] = "mutated-desc"
	assert.Equal(t, "us-east-1", enc.Describe().Config["aws"].(map[string]any)["region"])

	blob, err := json.Marshal(sealed{
		Version:      sealedVersion,
		EncryptedKey: nil,
		Payload:      []byte("123456789012"),
	})
	require.NoError(t, err)
	_, err = enc.Decrypt(t.Context(), blob)
	require.Error(t, err)
	assert.False(t, called.Load())
}
