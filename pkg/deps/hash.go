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

	"github.com/cloudboss/unobin/pkg/asset"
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
	for _, p := range slices.Sorted(maps.Keys(paths)) {
		if mode := paths[p]; mode != "" {
			fmt.Fprintf(h, "asset %s\n%d\n", mode, len(p))
			if mode == "directory" {
				fmt.Fprintln(h, p)
				continue
			}
		}
		body, err := fs.ReadFile(fsys, p)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%s\n%d\n", p, len(body))
		h.Write(body)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

func ubProjectHashPaths(fsys fs.FS) (map[string]string, error) {
	seen := map[string]string{}
	var assetPaths []string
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
			seen[p] = ""
			assetPaths = append(assetPaths, assets...)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(assetPaths)
	for _, assetPath := range assetPaths {
		if seen[assetPath] != "" {
			continue
		}
		if err := collectAssetHashPaths(fsys, assetPath, seen); err != nil {
			return nil, err
		}
	}
	return seen, nil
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
			joined, err := asset.ResolveSourcePath(baseDir, decl.Source.Value)
			if err != nil || !fs.ValidPath(joined) {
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

func collectAssetHashPaths(fsys fs.FS, target string, seen map[string]string) error {
	_, err := fs.Stat(fsys, target)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	return fs.WalkDir(fsys, target, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%s: symlink is not supported", p)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		mode, err := asset.NormalizeMode(info.Mode())
		if err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		if d.IsDir() {
			mode = "directory"
		}
		seen[p] = mode
		return nil
	})
}
