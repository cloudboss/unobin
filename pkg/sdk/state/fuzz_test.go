package state

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/cloudboss/unobin/internal/fuzzgen"
	sdkencrypt "github.com/cloudboss/unobin/pkg/sdk/encrypt"
)

type fuzzNoopEncrypter struct{}

func (fuzzNoopEncrypter) Describe() sdkencrypt.Description {
	return sdkencrypt.Description{KeySource: "noop"}
}

func (fuzzNoopEncrypter) Encrypt(_ context.Context, plaintext []byte) ([]byte, error) {
	return bytes.Clone(plaintext), nil
}

func (fuzzNoopEncrypter) Decrypt(_ context.Context, ciphertext []byte) ([]byte, error) {
	return bytes.Clone(ciphertext), nil
}

func FuzzDecodeSnapshotAndEnvelope(f *testing.F) {
	snap := NewSnapshot(FactoryInfo{
		Name: "app", Version: "v1.0.0", ContentRevision: "rev1",
	}, "dev")
	if b, err := EncodeSnapshot(snap); err == nil {
		f.Add(b)
		if env, err := Seal(context.Background(), b, PayloadTypeState, fuzzNoopEncrypter{}); err == nil {
			f.Add(env)
		}
	}
	f.Add([]byte(`{}`))
	f.Add([]byte(`{"format-version":3}`))

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 32<<10 {
			return
		}
		if decoded, err := DecodeSnapshot(data); err == nil {
			if err := decoded.Validate(); err != nil {
				t.Fatalf("DecodeSnapshot returned invalid snapshot: %v", err)
			}
			reencoded, err := EncodeSnapshot(decoded)
			if err != nil {
				t.Fatalf("EncodeSnapshot failed on decoded snapshot: %v", err)
			}
			reparsed, err := DecodeSnapshot(reencoded)
			if err != nil {
				t.Fatalf("re-DecodeSnapshot failed: %v", err)
			}
			if err := reparsed.Validate(); err != nil {
				t.Fatalf("re-decoded snapshot failed Validate: %v", err)
			}
		}

		var proj Projection
		if err := json.Unmarshal(data, &proj); err == nil {
			if err := proj.Validate(); err == nil {
				b, err := json.Marshal(proj)
				if err != nil {
					t.Fatalf("Projection.MarshalJSON failed: %v", err)
				}
				var proj2 Projection
				if err := json.Unmarshal(b, &proj2); err != nil {
					t.Fatalf("Projection re-Unmarshal failed: %v", err)
				}
				if err := CompareProjections(proj, proj2); err != nil {
					t.Fatalf("Projection marshal-unmarshal mismatch: %v", err)
				}
			}
		}

		resolve := func(_ context.Context, ref *Ref) (sdkencrypt.Encrypter, error) {
			if ref != nil && ref.Name == "noop" {
				return fuzzNoopEncrypter{}, nil
			}
			return nil, context.Canceled
		}
		_, _ = Open(context.Background(), data, PayloadTypeState, resolve)
		_, _ = Open(context.Background(), data, PayloadTypePlan, resolve)
	})
}

func FuzzRevisionsAndPathSegments(f *testing.F) {
	f.Add("prod", "prefix/sub", []byte("000001\n"))
	f.Add("../escape", "a/../b", []byte("rev-1\n"))
	f.Add("a/b", "", []byte(""))

	f.Fuzz(func(t *testing.T, seg, prefix string, curBody []byte) {
		if len(seg) > 256 || len(prefix) > 256 || len(curBody) > 256 {
			return
		}
		if err := ValidatePathSegment("stack", seg); err == nil {
			if seg == "" || seg == "." || seg == ".." ||
				strings.ContainsAny(seg, `/\`) || strings.ContainsRune(seg, 0) {
				t.Fatalf("ValidatePathSegment accepted unsafe segment %q", seg)
			}
		}
		if norm, err := NormalizePrefix(prefix); err == nil {
			for part := range strings.SplitSeq(norm, "/") {
				if part == ".." || part == "." {
					t.Fatalf("NormalizePrefix(%q) = %q contains traversal segment", prefix, norm)
				}
			}
		}
		if rev, err := ParseCurrentRevision(curBody); err == nil {
			if err := ValidateRevision(rev); err != nil {
				t.Fatalf("ParseCurrentRevision returned invalid revision %q: %v", rev, err)
			}
		}

		cur := fuzzgen.New(curBody)
		n := cur.Count(8)
		revs := make([]string, n)
		for i := range n {
			revs[i] = cur.String(16)
		}
		s1 := SortRevisions(revs)
		s2 := SortRevisions(s1)
		if len(s1) != len(s2) {
			t.Fatalf("SortRevisions changed length")
		}
		for i := range s1 {
			if s1[i] != s2[i] {
				t.Fatalf("SortRevisions not idempotent: %v vs %v", s1, s2)
			}
		}
	})
}
