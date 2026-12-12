package asset

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	pathpkg "path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/cloudboss/unobin/pkg/lang/syntax"
	"github.com/cloudboss/unobin/pkg/resolve"
)

func Capture(
	source *resolve.Source,
	sourceFile syntax.SourceFileSpec,
	declarations []syntax.AssetDecl,
	outputPath string,
) (*CapturedSet, error) {
	if len(declarations) == 0 {
		return nil, nil
	}
	boundary, err := captureSourceBoundary(source, sourceFile)
	if err != nil {
		return nil, err
	}
	if err := validateDeclarationNames(declarations); err != nil {
		return nil, err
	}

	assets := make([]CapturedAsset, 0, len(declarations))
	for _, declaration := range declarations {
		if declaration.Source == nil {
			return nil, fmt.Errorf("asset %q has no source", declaration.Name.Name)
		}
		sourcePath, err := resolveAssetSource(boundary.baseDir, declaration.Source.Value)
		if err != nil {
			return nil, fmt.Errorf("asset %q: %w", declaration.Name.Name, err)
		}
		entries, err := captureSourceEntries(boundary, sourcePath, outputPath)
		if err != nil {
			return nil, fmt.Errorf(
				"asset %q source %q: %w",
				declaration.Name.Name,
				declaration.Source.Value,
				err,
			)
		}
		assets = append(assets, CapturedAsset{
			Name:    declaration.Name.Name,
			Entries: entries,
		})
	}
	slices.SortFunc(assets, func(a, b CapturedAsset) int {
		return strings.Compare(a.Name, b.Name)
	})
	id, err := assetSetID(assets)
	if err != nil {
		return nil, err
	}
	return &CapturedSet{ID: id, Assets: assets}, nil
}

type sourceBoundary struct {
	fsys    fs.FS
	baseDir string
	osRoot  string
}

func captureSourceBoundary(
	source *resolve.Source,
	sourceFile syntax.SourceFileSpec,
) (sourceBoundary, error) {
	if source == nil {
		return sourceBoundary{}, fmt.Errorf("capture assets: missing declaring source")
	}
	if source.ProjectFS != nil {
		filePath, err := cleanSourceFilePath(sourceFile.ProjectRelPath)
		if err != nil {
			return sourceBoundary{}, fmt.Errorf("capture assets: project file path: %w", err)
		}
		return sourceBoundary{
			fsys:    source.ProjectFS,
			baseDir: pathpkg.Dir(filePath),
			osRoot:  source.ProjectPath,
		}, nil
	}
	if source.FS == nil {
		return sourceBoundary{}, fmt.Errorf("capture assets: missing declaring filesystem")
	}
	filePath, err := cleanSourceFilePath(sourceFile.PackageRelPath)
	if err != nil {
		return sourceBoundary{}, fmt.Errorf("capture assets: package file path: %w", err)
	}
	return sourceBoundary{
		fsys:    source.FS,
		baseDir: pathpkg.Dir(filePath),
		osRoot:  source.Path,
	}, nil
}

func cleanSourceFilePath(value string) (string, error) {
	if value == "" {
		return "", fmt.Errorf("path is empty")
	}
	if strings.Contains(value, `\`) || pathpkg.IsAbs(value) {
		return "", fmt.Errorf("path %q is not a relative slash path", value)
	}
	clean := pathpkg.Clean(value)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("path %q is outside its filesystem boundary", value)
	}
	return clean, nil
}

func validateDeclarationNames(declarations []syntax.AssetDecl) error {
	names := make(map[string]struct{}, len(declarations))
	for _, declaration := range declarations {
		name := declaration.Name.Name
		if name == "" {
			return fmt.Errorf("asset name is empty")
		}
		if _, ok := names[name]; ok {
			return fmt.Errorf("duplicate asset name %q", name)
		}
		names[name] = struct{}{}
	}
	return nil
}

func resolveAssetSource(baseDir, value string) (string, error) {
	if value == "" {
		return "", fmt.Errorf("source path is empty")
	}
	if strings.Contains(value, `\`) ||
		pathpkg.IsAbs(value) ||
		filepath.IsAbs(value) ||
		filepath.VolumeName(value) != "" ||
		hasDrivePrefix(value) {
		return "", fmt.Errorf("source path %q must be relative", value)
	}
	resolved := pathpkg.Clean(pathpkg.Join(baseDir, value))
	if resolved == ".." || strings.HasPrefix(resolved, "../") {
		return "", fmt.Errorf("source path %q resolves outside its filesystem boundary", value)
	}
	return resolved, nil
}

func hasDrivePrefix(value string) bool {
	if len(value) < 2 || value[1] != ':' {
		return false
	}
	return value[0] >= 'A' && value[0] <= 'Z' ||
		value[0] >= 'a' && value[0] <= 'z'
}

func captureSourceEntries(
	boundary sourceBoundary,
	sourcePath string,
	outputPath string,
) ([]CapturedEntry, error) {
	if boundary.osRoot != "" {
		absoluteSource := filepath.Join(
			boundary.osRoot,
			filepath.FromSlash(sourcePath),
		)
		if outputPath != "" {
			if err := rejectOutputOverlap(absoluteSource, outputPath); err != nil {
				return nil, err
			}
		}
		return captureOSEntries(boundary.osRoot, sourcePath)
	}
	return captureFSEntries(boundary.fsys, sourcePath)
}

const maxSymlinkHops = 40

func rejectOutputOverlap(sourcePath, outputPath string) error {
	sourceAbs, err := filepath.Abs(sourcePath)
	if err != nil {
		return err
	}
	outputAbs, err := filepath.Abs(outputPath)
	if err != nil {
		return err
	}
	if err := checkOSOverlap(sourceAbs, outputAbs); err != nil {
		return err
	}
	sourceReal, err := resolvePathForOverlap(sourceAbs)
	if err != nil {
		return err
	}
	outputReal, err := resolvePathForOverlap(outputAbs)
	if err != nil {
		return err
	}
	if sourceReal != sourceAbs || outputReal != outputAbs {
		if err := checkOSOverlap(sourceReal, outputReal); err != nil {
			return err
		}
	}
	return nil
}

func checkOSOverlap(sourcePath, outputPath string) error {
	sourceContainsOutput, err := containsOSPath(sourcePath, outputPath)
	if err != nil {
		return err
	}
	outputContainsSource, err := containsOSPath(outputPath, sourcePath)
	if err != nil {
		return err
	}
	if sourceContainsOutput || outputContainsSource {
		return fmt.Errorf(
			"asset source %s and generated output %s overlap",
			sourcePath,
			outputPath,
		)
	}
	return nil
}

// resolvePathForOverlap resolves symlinks in an absolute path even when
// trailing components or symlink targets do not yet exist on disk.
func resolvePathForOverlap(absPath string) (string, error) {
	current := filepath.Clean(absPath)
	for range maxSymlinkHops {
		resolved, err := filepath.EvalSymlinks(current)
		if err == nil {
			return resolved, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		next, changed, err := peelMissingOrDangling(current)
		if err != nil {
			return "", err
		}
		if !changed {
			return next, nil
		}
		current = next
	}
	return "", fmt.Errorf("too many symlink hops resolving %s", absPath)
}

func peelMissingOrDangling(absPath string) (string, bool, error) {
	probe := absPath
	var tail []string
	for {
		info, err := os.Lstat(probe)
		if err == nil {
			if info.Mode()&fs.ModeSymlink != 0 {
				target, err := os.Readlink(probe)
				if err != nil {
					return "", false, err
				}
				if !filepath.IsAbs(target) {
					target = filepath.Join(filepath.Dir(probe), target)
				}
				return joinReversedTail(target, tail), true, nil
			}
			resolved, err := filepath.EvalSymlinks(probe)
			if err != nil {
				return "", false, err
			}
			return joinReversedTail(resolved, tail), false, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", false, err
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			return absPath, false, nil
		}
		tail = append(tail, filepath.Base(probe))
		probe = parent
	}
}

func joinReversedTail(base string, tail []string) string {
	parts := make([]string, 0, len(tail)+1)
	parts = append(parts, base)
	for i := len(tail) - 1; i >= 0; i-- {
		parts = append(parts, tail[i])
	}
	return filepath.Join(parts...)
}

func containsOSPath(parent, child string) (bool, error) {
	relative, err := filepath.Rel(parent, child)
	if err != nil {
		return false, err
	}
	return relative == "." ||
		(relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))), nil
}

func captureOSEntries(osRoot, displayRoot string) ([]CapturedEntry, error) {
	rootDir, err := os.OpenRoot(osRoot)
	if err != nil {
		return nil, captureOSFileError(err, displayRoot)
	}
	defer func() { _ = rootDir.Close() }()

	if err := validateOSCapturePath(rootDir, displayRoot); err != nil {
		return nil, err
	}

	var entries []CapturedEntry
	err = fs.WalkDir(rootDir.FS(), displayRoot, func(
		current string,
		_ fs.DirEntry,
		walkErr error,
	) error {
		if walkErr != nil {
			return captureOSFileError(walkErr, current)
		}
		info, err := rootDir.Lstat(current)
		if err != nil {
			return captureOSFileError(err, current)
		}
		entry, err := capturedEntryFromMode(current, info.Mode())
		if err != nil {
			return err
		}
		entry.InternalPath, err = internalPathFromRoot(displayRoot, current)
		if err != nil {
			return err
		}
		if entry.Kind == EntryKindFile {
			entry.Content, err = rootDir.ReadFile(current)
			if err != nil {
				return captureOSFileError(err, current)
			}
		}
		entries = append(entries, entry)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return completeCapturedEntries(entries)
}

func validateOSCapturePath(rootDir *os.Root, displayRoot string) error {
	if displayRoot == "." {
		info, err := rootDir.Lstat(".")
		if err != nil {
			return captureOSFileError(err, displayRoot)
		}
		return validateCapturedMode(displayRoot, info.Mode())
	}
	parts := strings.Split(displayRoot, "/")
	current := ""
	for i, part := range parts {
		if i == 0 {
			current = part
		} else {
			current += "/" + part
		}
		info, err := rootDir.Lstat(current)
		if err != nil {
			return captureOSFileError(err, displayRoot)
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%s: symlink is not supported", current)
		}
		if i == len(parts)-1 {
			return validateCapturedMode(displayRoot, info.Mode())
		}
	}
	return nil
}

func captureOSFileError(err error, displayPath string) error {
	pathErr, ok := errors.AsType[*fs.PathError](err)
	if !ok {
		return err
	}
	cause := pathErr.Err
	switch {
	case errors.Is(err, fs.ErrNotExist):
		cause = fs.ErrNotExist
	case errors.Is(err, fs.ErrPermission):
		cause = fs.ErrPermission
	}
	return &fs.PathError{Op: "capture", Path: displayPath, Err: cause}
}

func captureFSEntries(fsys fs.FS, root string) ([]CapturedEntry, error) {
	if fsys == nil {
		return nil, fmt.Errorf("missing source filesystem")
	}
	if err := validateFSCapturePath(fsys, root); err != nil {
		return nil, err
	}

	var entries []CapturedEntry
	err := fs.WalkDir(fsys, root, func(
		current string,
		dirEntry fs.DirEntry,
		walkErr error,
	) error {
		if walkErr != nil {
			return walkErr
		}
		if dirEntry.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%s: symlink is not supported", current)
		}
		info, err := dirEntry.Info()
		if err != nil {
			return err
		}
		entry, err := capturedEntryFromMode(current, info.Mode())
		if err != nil {
			return err
		}
		entry.InternalPath, err = internalPathFromRoot(root, current)
		if err != nil {
			return err
		}
		if entry.Kind == EntryKindFile {
			entry.Content, err = fs.ReadFile(fsys, current)
			if err != nil {
				return err
			}
		}
		entries = append(entries, entry)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return completeCapturedEntries(entries)
}

func validateFSCapturePath(fsys fs.FS, root string) error {
	if root == "." {
		info, err := fs.Stat(fsys, root)
		if err != nil {
			return err
		}
		return validateCapturedMode(root, info.Mode())
	}
	parts := strings.Split(root, "/")
	parent := "."
	rlfs, hasReadLink := fsys.(fs.ReadLinkFS)
	for i, part := range parts {
		current := part
		if parent != "." {
			current = parent + "/" + part
		}
		isLeaf := i == len(parts)-1
		if hasReadLink {
			info, err := rlfs.Lstat(current)
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					return &fs.PathError{Op: "capture", Path: root, Err: fs.ErrNotExist}
				}
				return err
			}
			if info.Mode()&fs.ModeSymlink != 0 {
				return fmt.Errorf("%s: symlink is not supported", current)
			}
			if isLeaf {
				return validateCapturedMode(root, info.Mode())
			}
			parent = current
			continue
		}
		entry, err := findDirEntry(fsys, parent, part, root)
		if err != nil {
			return err
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%s: symlink is not supported", current)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%s: symlink is not supported", current)
		}
		if isLeaf {
			return validateCapturedMode(root, info.Mode())
		}
		parent = current
	}
	return nil
}

func findDirEntry(fsys fs.FS, parent, base, root string) (fs.DirEntry, error) {
	entries, err := fs.ReadDir(fsys, parent)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, &fs.PathError{Op: "capture", Path: root, Err: fs.ErrNotExist}
		}
		return nil, err
	}
	for _, entry := range entries {
		if entry.Name() == base {
			return entry, nil
		}
	}
	return nil, &fs.PathError{Op: "capture", Path: root, Err: fs.ErrNotExist}
}

func internalPathFromRoot(root, current string) (string, error) {
	if current == root {
		return "", nil
	}
	if root == "." {
		return current, nil
	}
	relative, ok := strings.CutPrefix(current, root+"/")
	if !ok {
		return "", fmt.Errorf("%s is outside asset root %s", current, root)
	}
	return relative, nil
}

func capturedEntryFromMode(path string, mode fs.FileMode) (CapturedEntry, error) {
	if err := validateCapturedMode(path, mode); err != nil {
		return CapturedEntry{}, err
	}
	normalized, err := normalizeMode(mode)
	if err != nil {
		return CapturedEntry{}, fmt.Errorf("%s: %w", path, err)
	}
	kind := EntryKindFile
	if mode.IsDir() {
		kind = EntryKindDirectory
	}
	return CapturedEntry{Kind: kind, Mode: normalized}, nil
}

func validateCapturedMode(path string, mode fs.FileMode) error {
	if mode&fs.ModeSymlink != 0 {
		return fmt.Errorf("%s: symlink is not supported", path)
	}
	if _, err := normalizeMode(mode); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func completeCapturedEntries(entries []CapturedEntry) ([]CapturedEntry, error) {
	slices.SortFunc(entries, func(a, b CapturedEntry) int {
		return strings.Compare(a.InternalPath, b.InternalPath)
	})
	for i := range entries {
		if entries[i].Kind != EntryKindFile {
			continue
		}
		entries[i].ContentSize = int64(len(entries[i].Content))
		entries[i].ContentSHA256 = contentSHA256(entries[i].Content)
		entries[i].EntryIdentity = entryIdentity(
			entries[i].Kind,
			entries[i].Mode,
			entries[i].ContentSHA256,
		)
	}

	for index, entry := range slices.Backward(entries) {
		if entry.Kind != EntryKindDirectory {
			continue
		}
		archiveEntries := directoryArchiveEntries(entries, entries[index].InternalPath)
		archive, err := canonicalDirectoryArchive(archiveEntries)
		if err != nil {
			return nil, err
		}
		entries[index].ContentSize = int64(len(archive))
		entries[index].ContentSHA256 = contentSHA256(archive)
		entries[index].EntryIdentity = entryIdentity(
			entries[index].Kind,
			entries[index].Mode,
			entries[index].ContentSHA256,
		)
	}
	return entries, nil
}

func directoryArchiveEntries(entries []CapturedEntry, directory string) []CapturedEntry {
	if directory == "" {
		return entries
	}
	compare := func(entry CapturedEntry, path string) int {
		return strings.Compare(entry.InternalPath, path)
	}
	root, found := slices.BinarySearchFunc(entries, directory, compare)
	if !found {
		return nil
	}
	prefix := directory + "/"
	start, _ := slices.BinarySearchFunc(entries, prefix, compare)
	end := start
	for end < len(entries) && strings.HasPrefix(entries[end].InternalPath, prefix) {
		end++
	}
	selected := make([]CapturedEntry, 1, 1+end-start)
	selected[0] = entries[root]
	selected[0].InternalPath = ""
	for _, entry := range entries[start:end] {
		entry.InternalPath = entry.InternalPath[len(prefix):]
		selected = append(selected, entry)
	}
	return selected
}

func pathWithinDirectory(directory, candidate string) (string, bool) {
	if candidate == directory {
		return "", true
	}
	if directory == "" {
		return candidate, true
	}
	relative, ok := strings.CutPrefix(candidate, directory+"/")
	return relative, ok
}
