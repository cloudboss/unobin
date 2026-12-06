package encrypters

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
)

// fakeKeyARN is the KeyId the fake returns from GenerateDataKey. The
// real service returns the key ARN there no matter how the request
// named the key.
const fakeKeyARN = "arn:aws:kms:us-east-1:000000000000:key/00000000-0000-0000-0000-000000000000"

type fakeDataKey struct {
	keyID     string
	keyARN    string
	plaintext []byte
}

// fakeKMS is an in-process KMS speaking just enough of the awsjson
// protocol for the encrypter: GenerateDataKey hands out a fresh
// 32-byte key and remembers it under an opaque wrapped blob, and
// Decrypt unwraps blobs this instance produced, rejecting mismatched
// KeyId values when the request specifies one.
type fakeKMS struct {
	mu      sync.Mutex
	keys    map[string]fakeDataKey
	gens    []string
	decKeys []string
}

func newFakeKMS() *fakeKMS {
	return &fakeKMS{keys: map[string]fakeDataKey{}}
}

func (f *fakeKMS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Header.Get("X-Amz-Target") {
	case "TrentService.GenerateDataKey":
		f.generateDataKey(w, r)
	case "TrentService.Decrypt":
		f.decrypt(w, r)
	default:
		w.WriteHeader(http.StatusNotImplemented)
	}
}

func (f *fakeKMS) generateDataKey(w http.ResponseWriter, r *http.Request) {
	var req struct {
		KeyId   string
		KeySpec string
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	plaintext := make([]byte, 32)
	if _, err := rand.Read(plaintext); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	wrapped := make([]byte, 16)
	if _, err := rand.Read(wrapped); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	keyARN := fakeKeyARN
	if req.KeyId != "" && req.KeyId != "alias/unobin-state" {
		keyARN = fmt.Sprintf(
			"arn:aws:kms:us-east-1:000000000000:key/%s", req.KeyId,
		)
	}
	f.mu.Lock()
	f.keys[hex.EncodeToString(wrapped)] = fakeDataKey{
		keyID:     req.KeyId,
		keyARN:    keyARN,
		plaintext: plaintext,
	}
	f.gens = append(f.gens, req.KeyId)
	f.mu.Unlock()
	writeJSON(w, map[string]any{
		"KeyId":          keyARN,
		"KeySpec":        req.KeySpec,
		"CiphertextBlob": wrapped,
		"Plaintext":      plaintext,
	})
}

func (f *fakeKMS) decrypt(w http.ResponseWriter, r *http.Request) {
	var req struct {
		KeyId          string
		CiphertextBlob string
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	wrapped, err := base64.StdEncoding.DecodeString(req.CiphertextBlob)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.decKeys = append(f.decKeys, req.KeyId)
	entry, ok := f.keys[hex.EncodeToString(wrapped)]
	f.mu.Unlock()
	if !ok {
		w.Header().Set("Content-Type", "application/x-amz-json-1.1")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"__type":"InvalidCiphertextException"}`))
		return
	}
	if req.KeyId != "" && req.KeyId != entry.keyID && req.KeyId != entry.keyARN {
		w.Header().Set("Content-Type", "application/x-amz-json-1.1")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"__type":"IncorrectKeyException"}`))
		return
	}
	writeJSON(w, map[string]any{
		"KeyId":     entry.keyARN,
		"Plaintext": entry.plaintext,
	})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/x-amz-json-1.1")
	body, _ := json.Marshal(v)
	_, _ = w.Write(body)
}

// generated returns the KeyId of every GenerateDataKey call.
func (f *fakeKMS) generated() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.gens))
	copy(out, f.gens)
	return out
}

// decryptCalls returns how many Decrypt requests the fake has served.
func (f *fakeKMS) decryptCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.decKeys)
}

func (f *fakeKMS) decryptedKeys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.decKeys))
	copy(out, f.decKeys)
	return out
}
