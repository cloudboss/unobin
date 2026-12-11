package toolchain

import (
	"compress/gzip"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/cloudboss/cachedeps"
)

const treeSitterVersion = "0.26.9"
const treeSitterReleaseURL = "https://github.com/tree-sitter/tree-sitter/releases/download/v" +
	treeSitterVersion + "/"

// TreeSitter pins the compressed standalone CLI used by grammar checks.
var TreeSitter = cachedeps.Dependency{
	Name: "tree-sitter.gz", Version: treeSitterVersion, Format: cachedeps.Binary,
	URLs: map[cachedeps.Platform]string{
		{OS: "linux", Arch: "amd64"}:  treeSitterReleaseURL + "tree-sitter-linux-x64.gz",
		{OS: "linux", Arch: "arm64"}:  treeSitterReleaseURL + "tree-sitter-linux-arm64.gz",
		{OS: "darwin", Arch: "amd64"}: treeSitterReleaseURL + "tree-sitter-macos-x64.gz",
		{OS: "darwin", Arch: "arm64"}: treeSitterReleaseURL + "tree-sitter-macos-arm64.gz",
	},
	SHA256: map[cachedeps.Platform]string{
		{OS: "linux", Arch: "amd64"}:  "9ce82137caa65864e7ca8b869fd391cef88c9bd2a01c4371b9c4dd26c2585efb",
		{OS: "linux", Arch: "arm64"}:  "c8feeb32115958cb44442ca4d68f6d66cf7605dbd65681e62342181ebdd6db3b",
		{OS: "darwin", Arch: "amd64"}: "a57b6044ad739ca3164cc20637db65352ccc9c69e1c34a7cda3e5a62d529b164",
		{OS: "darwin", Arch: "arm64"}: "e46725b2417c085b0761948abc0cc240bff6a3ab5d2128e3ad0de467ded3388d",
	},
}

// EnsureTreeSitter returns the pinned CLI, downloading and expanding it when needed.
func EnsureTreeSitter(out io.Writer) (string, error) {
	cache := cachedeps.New("unobin")
	cache.Output = out
	path, err := ensureGzipDependency(cache, TreeSitter)
	if err != nil {
		return "", fmt.Errorf("tree-sitter: %w", err)
	}
	return path, nil
}

func ensureGzipDependency(cache *cachedeps.Cache, dep cachedeps.Dependency) (string, error) {
	return ensureDependency(cache, dep, func() (string, error) {
		archive, err := ensureDownload(cache, dep)
		if err != nil {
			return "", err
		}
		executable := archive + ".bin"
		if _, err := os.Stat(executable); err == nil {
			return executable, nil
		} else if !os.IsNotExist(err) {
			return "", err
		}
		source, err := os.Open(archive)
		if err != nil {
			return "", err
		}
		defer func() { _ = source.Close() }()
		reader, err := gzip.NewReader(source)
		if err != nil {
			return "", err
		}
		defer func() { _ = reader.Close() }()
		target, err := os.CreateTemp(filepath.Dir(executable), ".tree-sitter-*")
		if err != nil {
			return "", err
		}
		defer func() {
			_ = target.Close()
			_ = os.Remove(target.Name())
		}()
		if _, err := io.Copy(target, reader); err != nil {
			return "", err
		}
		if err := target.Chmod(0o755); err != nil {
			return "", err
		}
		if err := target.Sync(); err != nil {
			return "", err
		}
		if err := target.Close(); err != nil {
			return "", err
		}
		if err := os.Rename(target.Name(), executable); err != nil {
			return "", err
		}
		return executable, nil
	})
}

func ensureDownload(cache *cachedeps.Cache, dep cachedeps.Dependency) (string, error) {
	dep.URLs = maps.Clone(dep.URLs)
	for attempt := 0; ; attempt++ {
		path, err := cache.Ensure(dep)
		if err == nil || attempt == 2 || !strings.HasSuffix(err.Error(), ": HTTP 618") {
			return path, err
		}
		// Request a fresh redirect when a cached signed download URL has expired.
		for platform, rawURL := range dep.URLs {
			parsed, err := url.Parse(rawURL)
			if err != nil {
				return "", err
			}
			query := parsed.Query()
			query.Set("unobin-download", strconv.FormatInt(time.Now().UnixNano(), 10))
			parsed.RawQuery = query.Encode()
			dep.URLs[platform] = parsed.String()
		}
	}
}
