package encrypters

import (
	"bytes"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	sdkencrypt "github.com/cloudboss/unobin/pkg/sdk/encrypt"
)

func TestEncrypterContractSuite(t *testing.T) {
	cases := []struct {
		name      string
		isNoop    bool
		construct func(t *testing.T) sdkencrypt.Encrypter
	}{
		{
			name:   "noop",
			isNoop: true,
			construct: func(*testing.T) sdkencrypt.Encrypter {
				return Noop{}
			},
		},
		{
			name: "env-key",
			construct: func(t *testing.T) sdkencrypt.Encrypter {
				setKey(t, "UB_CONTRACT_KEY")
				enc, err := NewEnvKey("UB_CONTRACT_KEY")
				require.NoError(t, err)
				return enc
			},
		},
		{
			name: "kms",
			construct: func(t *testing.T) sdkencrypt.Encrypter {
				fake := newFakeKMS()
				srv := httptest.NewServer(fake)
				t.Cleanup(srv.Close)
				enc, err := NewKMS(
					testClient(t, srv.URL),
					"alias/contract",
					map[string]any{"aws": map[string]any{"region": "us-east-1"}},
				)
				require.NoError(t, err)
				return enc
			},
		},
		{
			name: "gcp-kms",
			construct: func(t *testing.T) sdkencrypt.Encrypter {
				enc, err := NewGCPKMS(
					newFakeGCPKMSClient(),
					testGCPKMSKeyID,
					map[string]any{"gcp": map[string]any{"project": "demo"}},
				)
				require.NoError(t, err)
				return enc
			},
		},
	}

	payloads := [][]byte{
		{},
		[]byte("short text"),
		{0x00, 0xff, 0x01, 0xfe, 0x7f, 0x80},
		bytes.Repeat([]byte("unobin-payload-"), 2048),
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			enc := tc.construct(t)

			for _, plain := range payloads {
				ct, err := enc.Encrypt(t.Context(), plain)
				require.NoError(t, err)
				got, err := enc.Decrypt(t.Context(), ct)
				require.NoError(t, err)
				if len(plain) == 0 {
					assert.Empty(t, got)
				} else {
					assert.Equal(t, plain, got)
				}
			}

			desc := enc.Describe()
			assert.NotEmpty(t, desc.KeySource)
			if desc.Config != nil {
				desc.Config["mutated"] = "bad"
				assert.NotContains(t, enc.Describe().Config, "mutated")
			}

			if !tc.isNoop {
				sample := []byte("confidential state snapshot")
				ct1, err := enc.Encrypt(t.Context(), sample)
				require.NoError(t, err)
				ct2, err := enc.Encrypt(t.Context(), sample)
				require.NoError(t, err)
				assert.NotEqual(t, ct1, ct2, "repeated encryption must use fresh randomness")

				tampered := append([]byte(nil), ct1...)
				tampered[len(tampered)-1] ^= 0xff
				_, err = enc.Decrypt(t.Context(), tampered)
				require.Error(t, err, "tampered ciphertext must fail decryption")
			}

			var wg sync.WaitGroup
			for range 6 {
				wg.Go(func() {
					for range 8 {
						ct, err := enc.Encrypt(t.Context(), []byte("concurrent-data"))
						if assert.NoError(t, err) {
							pt, err := enc.Decrypt(t.Context(), ct)
							if assert.NoError(t, err) {
								assert.Equal(t, []byte("concurrent-data"), pt)
							}
						}
						_ = enc.Describe()
					}
				})
			}
			wg.Wait()
		})
	}
}
