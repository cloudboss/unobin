package asset

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"strings"
	"testing"
)

func FuzzAssetBundleAndReference(f *testing.F) {
	f.Add([]byte("not a zip"), "app", "dir/file.txt")
	f.Add([]byte("PK\x05\x06"+strings.Repeat("\x00", 18)), "my-asset", "../escape")
	f.Add([]byte{}, "a", "")

	digest := sha256.Sum256([]byte("payload"))
	hexDigest := hex.EncodeToString(digest[:])

	f.Fuzz(func(t *testing.T, zipBytes []byte, assetName, internalPath string) {
		if len(zipBytes) > 64<<10 || len(assetName) > 64 || len(internalPath) > 256 {
			return
		}
		if catalog, err := Open(zipBytes); err == nil {
			_ = catalog.Verify()
		}

		token := string(zipBytes)
		if ref, ok := ParseReference(token); ok {
			_ = DisplayReference(ref.Token)
			reencoded := referenceToken(ref.Kind, ref.EntryIdentity, ref.AssetName, ref.InternalPath)
			ref2, ok2 := ParseReference(reencoded)
			if !ok2 || ref2.AssetName != ref.AssetName || ref2.InternalPath != ref.InternalPath {
				t.Fatalf("ParseReference inverse mismatch for %q -> %q", token, reencoded)
			}
		}

		if validAssetName(assetName) && (internalPath == "" || validInternalPath(internalPath)) {
			tok := referenceToken(ReferenceKindPath, hexDigest, assetName, internalPath)
			ref, ok := ParseReference(tok)
			if !ok || ref.AssetName != assetName || ref.InternalPath != internalPath {
				t.Fatalf("referenceToken/ParseReference mismatch for (%q, %q)",
					assetName, internalPath)
			}
		}

		root := "/safe-root"
		if joined, err := safeMaterializeJoin(root, internalPath); err == nil {
			rel, relErr := filepath.Rel(root, joined)
			if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				t.Fatalf("safeMaterializeJoin(%q) escaped root: %q", internalPath, joined)
			}
		}
	})
}
