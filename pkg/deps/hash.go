package deps

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	pathpkg "path"
	"slices"
	"strings"

	"github.com/cloudboss/unobin/pkg/lang/syntax"
	"github.com/cloudboss/unobin/pkg/projectmarker"
)

func HashUBProject(fsys fs.FS) (string, error) {
	if fsys == nil {
		return "", fmt.Errorf("hash UB project: missing filesystem")
	}
	paths, err := ubProjectHashPaths(fsys)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	for _, p := range paths {
		body, err := fs.ReadFile(fsys, p)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%s\n%d\n", p, len(body))
		h.Write(body)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

func ubProjectHashPaths(fsys fs.FS) ([]string, error) {
	seen := map[string]bool{}
	var assetDirs []string
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == "." {
			return nil
		}
		if hiddenPath(p) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%s: symlink is not supported", p)
		}
		if d.IsDir() {
			marker, err := projectmarker.Classify(fsys, p)
			if err != nil {
				return err
			}
			if marker.Kind != projectmarker.None {
				return fs.SkipDir
			}
			return nil
		}
		if pathpkg.Base(p) == ProjectLockFileName || !strings.HasSuffix(p, ".ub") {
			return nil
		}
		include, assets, err := inspectUBHashFile(fsys, p)
		if err != nil {
			return err
		}
		if include {
			seen[p] = true
			assetDirs = append(assetDirs, assets...)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, assetPath := range assetDirs {
		if err := collectAssetHashPaths(fsys, assetPath, seen); err != nil {
			return nil, err
		}
	}
	return slices.Sorted(maps.Keys(seen)), nil
}

func hiddenPath(p string) bool {
	for part := range strings.SplitSeq(p, "/") {
		if strings.HasPrefix(part, ".") {
			return true
		}
	}
	return false
}

func inspectUBHashFile(fsys fs.FS, p string) (bool, []string, error) {
	body, err := fs.ReadFile(fsys, p)
	if err != nil {
		return false, nil, err
	}
	file, err := syntax.ParseSource(p, body)
	if err != nil {
		return false, nil, fmt.Errorf("%s: %w", p, err)
	}
	if file.Kind == syntax.FileStack {
		return false, nil, nil
	}
	var assets []string
	baseDir := pathpkg.Dir(p)
	addAssets := func(decls []syntax.AssetDecl) {
		for _, decl := range decls {
			raw := strings.TrimSpace(decl.Source.Value)
			if raw == "" || strings.HasPrefix(raw, "/") {
				continue
			}
			joined := pathpkg.Clean(pathpkg.Join(baseDir, raw))
			if joined == "." || joined == ".." || strings.HasPrefix(joined, "../") ||
				!fs.ValidPath(joined) {
				continue
			}
			assets = append(assets, joined)
		}
	}
	if file.Factory != nil {
		addAssets(file.Factory.Body.Assets)
	}
	if file.Library != nil {
		for _, exp := range file.Library.Exports {
			addAssets(exp.Body.Assets)
		}
	}
	return true, assets, nil
}

func collectAssetHashPaths(fsys fs.FS, target string, seen map[string]bool) error {
	info, err := fs.Stat(fsys, target)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("%s: symlink is not supported", target)
	}
	if !info.IsDir() {
		seen[target] = true
		return nil
	}
	return fs.WalkDir(fsys, target, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%s: symlink is not supported", p)
		}
		if !d.IsDir() {
			seen[p] = true
		}
		return nil
	})
}
