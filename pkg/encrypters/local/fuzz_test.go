package local

import (
	"bytes"
	"context"
	"encoding/base64"
	"testing"
)

func FuzzEnvKeyAEAD(f *testing.F) {
	f.Add([]byte("hello world"), uint16(0), uint8(1))
	f.Add([]byte(""), uint16(0), uint8(0x80))
	f.Add([]byte(`{"format-version":3}`), uint16(12), uint8(4))

	keyBytes := make([]byte, 32)
	for i := range keyBytes {
		keyBytes[i] = byte(i + 1)
	}
	f.Setenv("UNOBIN_FUZZ_ENV_KEY", base64.StdEncoding.EncodeToString(keyBytes))
	enc, err := NewEnvKey("UNOBIN_FUZZ_ENV_KEY")
	if err != nil {
		f.Fatalf("NewEnvKey: %v", err)
	}

	f.Fuzz(func(t *testing.T, plaintext []byte, flipPos uint16, flipMask uint8) {
		if len(plaintext) > 32<<10 {
			return
		}
		ctx := context.Background()
		ct1, err := enc.Encrypt(ctx, plaintext)
		if err != nil {
			t.Fatalf("Encrypt failed: %v", err)
		}
		ct2, err := enc.Encrypt(ctx, plaintext)
		if err != nil {
			t.Fatalf("second Encrypt failed: %v", err)
		}
		if bytes.Equal(ct1, ct2) {
			t.Fatalf("Encrypt reused nonce/ciphertext for identical plaintext")
		}

		got, err := enc.Decrypt(ctx, ct1)
		if err != nil {
			t.Fatalf("Decrypt failed on valid ciphertext: %v", err)
		}
		if !bytes.Equal(got, plaintext) {
			t.Fatalf("Decrypt mismatch: want %x, got %x", plaintext, got)
		}

		if flipMask == 0 {
			flipMask = 1
		}
		tampered := bytes.Clone(ct1)
		idx := int(flipPos) % len(tampered)
		tampered[idx] ^= flipMask
		if _, err := enc.Decrypt(ctx, tampered); err == nil {
			t.Fatalf("Decrypt accepted tampered ciphertext (flipped byte %d mask 0x%x)", idx, flipMask)
		}

		truncLen := int(flipPos) % len(ct1)
		if _, err := enc.Decrypt(ctx, ct1[:truncLen]); err == nil {
			t.Fatalf("Decrypt accepted truncated ciphertext len %d < %d", truncLen, len(ct1))
		}
	})
}
