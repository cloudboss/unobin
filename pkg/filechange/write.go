package filechange

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"

	ufs "github.com/cloudboss/unobin/pkg/fs"
)

// WriteFile atomically writes content and reports the resulting file action.
func WriteFile(path string, content []byte, mode fs.FileMode) (Change, error) {
	beforeInfo, err := os.Lstat(path)
	beforeExists := true
	if errors.Is(err, fs.ErrNotExist) {
		beforeExists = false
	} else if err != nil {
		return Change{}, err
	}
	if beforeExists && beforeInfo.Mode().IsRegular() &&
		beforeInfo.Mode().Perm() == mode.Perm() &&
		beforeInfo.Size() == int64(len(content)) {
		_, digest, err := hashFile(path)
		if err != nil {
			return Change{}, err
		}
		if digest == sha256.Sum256(content) {
			return Change{Path: path, Action: ActionUnchanged}, nil
		}
	}
	if writeErr := ufs.WriteFileAtomic(path, content, mode); writeErr != nil {
		if _, published := errors.AsType[*ufs.PublicationError](writeErr); published {
			action := ActionCreated
			if beforeExists {
				action = ActionUpdated
			}
			return Change{Path: path, Action: action}, writeErr
		}
		after, afterErr := snapshotFile(path)
		if afterErr != nil {
			return Change{}, errors.Join(writeErr, afterErr)
		}
		if !beforeExists {
			if after.exists {
				return Change{Path: path, Action: ActionCreated}, writeErr
			}
			return Change{}, writeErr
		}
		if !after.exists {
			return Change{Path: path, Action: ActionRemoved}, writeErr
		}
		return Change{Path: path, Action: ActionUnchanged}, writeErr
	}
	if beforeExists {
		return Change{Path: path, Action: ActionUpdated}, nil
	}
	return Change{Path: path, Action: ActionCreated}, nil
}

// PublishFile atomically replaces destPath with stagedPath and reports the
// resulting file action without re-reading destPath after the rename.
func PublishFile(stagedPath, destPath string) (Change, error) {
	stagedInfo, err := os.Lstat(stagedPath)
	if err != nil {
		return Change{}, fmt.Errorf("stat staged file %q: %w", stagedPath, err)
	}
	beforeInfo, err := os.Lstat(destPath)
	if errors.Is(err, fs.ErrNotExist) {
		if err := os.Rename(stagedPath, destPath); err != nil {
			return Change{}, err
		}
		return Change{Path: destPath, Action: ActionCreated}, nil
	}
	if err != nil {
		return Change{}, fmt.Errorf("observe %q before publish: %w", destPath, err)
	}
	if beforeInfo.Mode().IsRegular() && stagedInfo.Mode().IsRegular() &&
		beforeInfo.Mode().Perm() == stagedInfo.Mode().Perm() &&
		beforeInfo.Size() == stagedInfo.Size() {
		equal, err := filesEqual(destPath, stagedPath)
		if err != nil {
			return Change{}, err
		}
		if equal {
			return Change{Path: destPath, Action: ActionUnchanged}, nil
		}
	}
	if err := os.Rename(stagedPath, destPath); err != nil {
		return Change{}, err
	}
	return Change{Path: destPath, Action: ActionUpdated}, nil
}

func filesEqual(aPath, bPath string) (bool, error) {
	aFile, err := os.Open(aPath)
	if err != nil {
		return false, err
	}
	defer func() { _ = aFile.Close() }()
	bFile, err := os.Open(bPath)
	if err != nil {
		return false, err
	}
	defer func() { _ = bFile.Close() }()
	return readersEqual(aFile, bFile)
}

func readersEqual(aFile, bFile io.Reader) (bool, error) {
	const chunkSize = 32 * 1024
	aBuf := make([]byte, chunkSize)
	bBuf := make([]byte, chunkSize)
	for {
		aN, aErr := io.ReadFull(aFile, aBuf)
		bN, bErr := io.ReadFull(bFile, bBuf)
		aEOF := errors.Is(aErr, io.EOF) || errors.Is(aErr, io.ErrUnexpectedEOF)
		bEOF := errors.Is(bErr, io.EOF) || errors.Is(bErr, io.ErrUnexpectedEOF)
		if aErr != nil && !aEOF {
			return false, aErr
		}
		if bErr != nil && !bEOF {
			return false, bErr
		}
		if aN != bN || !bytes.Equal(aBuf[:aN], bBuf[:bN]) {
			return false, nil
		}
		if aEOF && bEOF {
			return true, nil
		}
		if aEOF != bEOF {
			return false, nil
		}
	}
}

// Observe runs mutate once and reports the resulting actions for paths.
func Observe(paths []string, mutate func() error) ([]Change, error) {
	if mutate == nil {
		return []Change{}, errors.New("file change observer requires a mutation")
	}
	unique := make([]string, 0, len(paths))
	before := make(map[string]fileSnapshot, len(paths))
	for _, path := range paths {
		if _, ok := before[path]; ok {
			continue
		}
		snapshot, err := snapshotFile(path)
		if err != nil {
			return []Change{}, fmt.Errorf("observe %q before mutation: %w", path, err)
		}
		unique = append(unique, path)
		before[path] = snapshot
	}
	mutationErr := mutate()
	changes := make([]Change, 0, len(unique))
	var observationErrs []error
	for _, path := range unique {
		after, err := snapshotFile(path)
		if err != nil {
			observationErrs = append(observationErrs,
				fmt.Errorf("observe %q after mutation: %w", path, err))
			continue
		}
		change := observedChange(path, before[path], after)
		if change.Path != "" {
			changes = append(changes, change)
		}
	}
	return Sort(changes), errors.Join(mutationErr, errors.Join(observationErrs...))
}

type fileSnapshot struct {
	exists bool
	kind   fs.FileMode
	perm   fs.FileMode
	size   int64
	digest [sha256.Size]byte
}

func snapshotFile(path string) (fileSnapshot, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return fileSnapshot{}, nil
	}
	if err != nil {
		return fileSnapshot{}, err
	}
	snapshot := fileSnapshot{
		exists: true,
		kind:   info.Mode().Type(),
		perm:   info.Mode().Perm(),
	}
	switch {
	case info.Mode().IsRegular():
		snapshot.size, snapshot.digest, err = hashFile(path)
	case info.Mode()&os.ModeSymlink != 0:
		var target string
		target, err = os.Readlink(path)
		if err == nil {
			snapshot.size = int64(len(target))
			snapshot.digest = sha256.Sum256([]byte(target))
		}
	}
	return snapshot, err
}

func hashFile(path string) (int64, [sha256.Size]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, [sha256.Size]byte{}, err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return 0, [sha256.Size]byte{}, err
	}
	var sum [sha256.Size]byte
	copy(sum[:], h.Sum(nil))
	return n, sum, nil
}

func observedChange(path string, before, after fileSnapshot) Change {
	switch {
	case !before.exists && after.exists:
		return Change{Path: path, Action: ActionCreated}
	case before.exists && !after.exists:
		return Change{Path: path, Action: ActionRemoved}
	case before.exists && after.exists:
		action := ActionUpdated
		if before.kind == after.kind && before.perm == after.perm &&
			before.size == after.size && before.digest == after.digest {
			action = ActionUnchanged
		}
		return Change{Path: path, Action: action}
	default:
		return Change{}
	}
}
