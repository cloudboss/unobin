package filechange

import (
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
	before, err := snapshotFile(path)
	if err != nil {
		return Change{}, err
	}
	if before.exists && before.kind.IsRegular() &&
		before.perm == mode.Perm() &&
		before.size == int64(len(content)) && before.digest == sha256.Sum256(content) {
		return Change{Path: path, Action: ActionUnchanged}, nil
	}
	writeErr := ufs.WriteFileAtomic(path, content, mode)
	after, observeErr := snapshotFile(path)
	if observeErr != nil {
		return Change{}, errors.Join(writeErr, observeErr)
	}
	change := observedChange(path, before, after)
	return change, writeErr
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
