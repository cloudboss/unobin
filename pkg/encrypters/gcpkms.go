package encrypters

import (
	"context"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/cloudboss/unobin/pkg/gcpcfg"
	sdkencrypt "github.com/cloudboss/unobin/pkg/sdk/encrypt"
)

var _ sdkencrypt.Encrypter = (*GCPKMS)(nil)

type GCPKMSConfig struct {
	KeyID string
	GCP   *gcpcfg.Configuration
}

func (c *GCPKMSConfig) Validate() error {
	if c.KeyID == "" {
		return fmt.Errorf("gcp-kms encrypter: %s is required", sdkencrypt.ConfigKeyID)
	}
	if c.GCP != nil {
		if err := c.GCP.Validate(); err != nil {
			return fmt.Errorf("gcp-kms encrypter: %w", err)
		}
	}
	return nil
}

// GCPKMSClient encrypts and decrypts data keys through Google Cloud KMS.
type GCPKMSClient interface {
	encryptDataKey(ctx context.Context, keyID string, plaintext []byte) ([]byte, error)
	decryptDataKey(ctx context.Context, keyID string, ciphertext []byte) ([]byte, error)
}

type GCPKMS struct {
	client GCPKMSClient
	keyID  string
	config map[string]any

	sealMu    sync.Mutex
	mu        sync.RWMutex
	sealer    cipher.AEAD
	wrapped   []byte
	unwrapped map[string]cipher.AEAD
}

func NewGCPKMS(client GCPKMSClient, keyID string, config map[string]any) (*GCPKMS, error) {
	if client == nil {
		return nil, errors.New("gcp-kms encrypter: client is required")
	}
	if keyID == "" {
		return nil, fmt.Errorf("gcp-kms encrypter: %s is required", sdkencrypt.ConfigKeyID)
	}
	return &GCPKMS{
		client:    client,
		keyID:     keyID,
		config:    cloneConfigMap(config),
		unwrapped: map[string]cipher.AEAD{},
	}, nil
}

func (k *GCPKMS) Describe() sdkencrypt.Description {
	config := cloneConfigMap(k.config)
	if config == nil {
		config = map[string]any{}
	}
	config[sdkencrypt.ConfigKeyID] = k.keyID
	return sdkencrypt.Description{KeySource: GCPKMSName, Config: config}
}

const gcpKMSSealedVersion = 1

type gcpKMSSealed struct {
	Version      int    `json:"version"`
	EncryptedKey []byte `json:"encrypted-key"`
	Payload      []byte `json:"payload"`
}

func (k *GCPKMS) Encrypt(ctx context.Context, plaintext []byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	aead, wrapped, err := k.sealKey(ctx)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	blob := gcpKMSSealed{
		Version:      gcpKMSSealedVersion,
		EncryptedKey: wrapped,
		Payload:      aead.Seal(nonce, nonce, plaintext, nil),
	}
	return json.Marshal(blob)
}

func (k *GCPKMS) sealKey(ctx context.Context) (cipher.AEAD, []byte, error) {
	k.mu.RLock()
	if k.sealer != nil {
		sealer, wrapped := k.sealer, k.wrapped
		k.mu.RUnlock()
		return sealer, wrapped, nil
	}
	k.mu.RUnlock()

	k.sealMu.Lock()
	defer k.sealMu.Unlock()

	k.mu.RLock()
	if k.sealer != nil {
		sealer, wrapped := k.sealer, k.wrapped
		k.mu.RUnlock()
		return sealer, wrapped, nil
	}
	k.mu.RUnlock()

	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, nil, err
	}
	defer clear(key)
	wrapped, err := k.client.encryptDataKey(ctx, k.keyID, key)
	if err != nil {
		return nil, nil, fmt.Errorf("gcp-kms encrypter: encrypt data key: %w", err)
	}
	aead, err := newAEAD(key)
	if err != nil {
		return nil, nil, err
	}
	copied := append([]byte(nil), wrapped...)
	k.mu.Lock()
	k.sealer = aead
	k.wrapped = copied
	k.unwrapped[string(copied)] = aead
	k.mu.Unlock()
	return aead, copied, nil
}

func (k *GCPKMS) Decrypt(ctx context.Context, ciphertext []byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var blob gcpKMSSealed
	if err := json.Unmarshal(ciphertext, &blob); err != nil {
		return nil, fmt.Errorf("gcp-kms encrypter: %w", err)
	}
	if blob.Version != gcpKMSSealedVersion {
		return nil, fmt.Errorf(
			"gcp-kms encrypter: unsupported version %d (this build expects %d)",
			blob.Version, gcpKMSSealedVersion)
	}
	if len(blob.EncryptedKey) == 0 {
		return nil, errors.New("gcp-kms encrypter: encrypted-key is empty")
	}
	aead, err := k.openKey(ctx, blob.EncryptedKey)
	if err != nil {
		return nil, err
	}
	if len(blob.Payload) < aead.NonceSize() {
		return nil, errors.New("gcp-kms encrypter: payload shorter than nonce")
	}
	nonce, payload := blob.Payload[:aead.NonceSize()], blob.Payload[aead.NonceSize():]
	opened, err := aead.Open(nil, nonce, payload, nil)
	if err != nil {
		return nil, fmt.Errorf("gcp-kms encrypter: %w", err)
	}
	return opened, nil
}

func (k *GCPKMS) openKey(ctx context.Context, wrapped []byte) (cipher.AEAD, error) {
	cacheKey := string(wrapped)
	k.mu.RLock()
	if aead, ok := k.unwrapped[cacheKey]; ok {
		k.mu.RUnlock()
		return aead, nil
	}
	k.mu.RUnlock()

	key, err := k.client.decryptDataKey(ctx, k.keyID, wrapped)
	if err != nil {
		return nil, fmt.Errorf("gcp-kms encrypter: decrypt data key: %w", err)
	}
	defer clear(key)
	aead, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	k.mu.Lock()
	if existing, ok := k.unwrapped[cacheKey]; ok {
		k.mu.Unlock()
		return existing, nil
	}
	k.unwrapped[cacheKey] = aead
	k.mu.Unlock()
	return aead, nil
}
