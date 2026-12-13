package local

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	ufs "github.com/cloudboss/unobin/pkg/fs"
	sdkencrypt "github.com/cloudboss/unobin/pkg/sdk/encrypt"
	sdkstate "github.com/cloudboss/unobin/pkg/sdk/state"
)

const maxRevAttempts = 100

// now returns the current time. Tests override it to freeze the clock
// and force the rev allocator to disambiguate collisions structurally.
var now = time.Now

var _ sdkstate.Backend = (*Store)(nil)

// Store reads and writes snapshots under a per-stack directory.
// Layout is as follows:
//
//	<Root>/<Factory>/<Stack>/
//	  current             // File containing the revision of the current snapshot.
//	  snapshots/
//	    <rev>.json.enc    // rev is an RFC3339Nano timestamp
//	    ...
type Store struct {
	Root    string
	Factory string

	stack string
	enc   sdkencrypt.Encrypter
	dir   string
}

// Stack returns the stack name this store was constructed
// for. Required by the Backend interface.
func (s *Store) Stack() string { return s.stack }

// NewStore returns a Store for the given factory and stack
// under root, creating the directory tree if it doesn't exist. The
// Encrypter is required, but a pass-through (encrypters.Noop) can be
// passed for tests.
func NewStore(
	root, factory, stack string,
	enc sdkencrypt.Encrypter,
) (*Store, error) {
	if factory == "" {
		return nil, errors.New("local store: factory is required")
	}
	if err := sdkstate.ValidatePathSegment("factory", factory); err != nil {
		return nil, fmt.Errorf("local store: %w", err)
	}
	if stack == "" {
		return nil, errors.New("local store: stack is required")
	}
	if err := sdkstate.ValidatePathSegment("stack", stack); err != nil {
		return nil, fmt.Errorf("local store: %w", err)
	}
	if enc == nil {
		return nil, errors.New("local store: encrypter is required")
	}
	dir := filepath.Join(root, factory, stack)
	if err := os.MkdirAll(filepath.Join(dir, "snapshots"), 0o700); err != nil {
		return nil, err
	}
	return &Store{
		Root:    root,
		Factory: factory,
		stack:   stack,
		enc:     enc,
		dir:     dir,
	}, nil
}

// Current returns the snapshot named by the current pointer. Returns
// sdkstate.ErrNoCurrent when no snapshot has been written yet.
func (s *Store) Current(ctx context.Context) (*sdkstate.Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rev, err := s.currentRev()
	if err != nil {
		return nil, err
	}
	return sdkstate.ReadSnapshot(ctx, s, rev)
}

// CurrentRev returns the rev the current pointer names, or sdkstate.ErrNoCurrent.
func (s *Store) CurrentRev(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return s.currentRev()
}

// Write commits snap to disk and returns its rev. The caller advances
// the current pointer with SetCurrent. Each rev starts as an
// RFC3339Nano timestamp; if a snapshot already exists at that path
// (because two writes share the same nanosecond), a numeric suffix
// is appended until the path is fresh, so uniqueness does not depend
// on the clock advancing between writes.
func (s *Store) Write(ctx context.Context, snap *sdkstate.Snapshot) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	body, err := sdkstate.EncodeSnapshot(snap)
	if err != nil {
		return "", err
	}
	sealed, err := sdkstate.Seal(ctx, body, sdkstate.PayloadTypeState, s.enc)
	if err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(filepath.Join(s.dir, "snapshots"), ".snapshot-*.tmp")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if _, err := tmp.Write(sealed); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	base := now().UTC().Format(time.RFC3339Nano)
	rev := base
	for attempt := range maxRevAttempts {
		if attempt > 0 {
			rev = fmt.Sprintf("%s_%d", base, attempt)
		}
		err := os.Link(tmpPath, s.snapshotPath(rev))
		if err == nil {
			return rev, ufs.SyncParent(s.snapshotPath(rev))
		}
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		return "", err
	}
	return "", fmt.Errorf("local store: could not allocate fresh revision after %d attempts",
		maxRevAttempts)
}

// Lock acquires the stack's exclusive lock by creating a marker
// file under the stack directory. Lock blocks until the marker
// can be created or ctx is canceled. The marker file holds the
// holder's pid and a unique token so Unlock only clears its own lock.
func (s *Store) Lock(ctx context.Context) (sdkstate.Lock, error) {
	path := filepath.Join(s.dir, "lock")
	token := lockToken()
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			if _, werr := f.Write(token); werr != nil {
				_ = f.Close()
				_ = os.Remove(path)
				return nil, werr
			}
			info, serr := f.Stat()
			if serr != nil {
				_ = f.Close()
				_ = os.Remove(path)
				return nil, serr
			}
			if cerr := f.Close(); cerr != nil {
				_ = os.Remove(path)
				return nil, cerr
			}
			return &fileLock{path: path, info: info, token: token}, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func lockToken() []byte {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return fmt.Appendf(nil, "%d\n", os.Getpid())
	}
	return fmt.Appendf(nil, "%d %s\n", os.Getpid(), hex.EncodeToString(b))
}

// ForceUnlock removes the lock marker without checking who holds it.
// Operators run this to recover after a leaked lock and must ensure
// no concurrent run is in progress.
func (s *Store) ForceUnlock(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	err := os.Remove(filepath.Join(s.dir, "lock"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

type fileLock struct {
	path  string
	info  os.FileInfo
	token []byte
}

func (l *fileLock) Unlock(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	curInfo, err := os.Lstat(l.path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	got, err := os.ReadFile(l.path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if !os.SameFile(l.info, curInfo) || !bytes.Equal(got, l.token) {
		return errors.New("local store: lock is held by another owner")
	}
	err = os.Remove(l.path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// SetCurrent atomically points "current" at the named rev. The snapshot
// must already exist.
func (s *Store) SetCurrent(ctx context.Context, rev string) error {
	if err := sdkstate.ValidateRevision(rev); err != nil {
		return fmt.Errorf("set-current %s: %w", rev, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := os.Stat(s.snapshotPath(rev)); err != nil {
		return fmt.Errorf("set-current %s: %w", rev, err)
	}
	return ufs.WriteFileAtomic(filepath.Join(s.dir, "current"), []byte(rev+"\n"), 0o600)
}

// Get returns the snapshot with the given rev.
func (s *Store) Get(ctx context.Context, rev string) (*sdkstate.Snapshot, error) {
	if err := sdkstate.ValidateRevision(rev); err != nil {
		return nil, fmt.Errorf("local store: get %s: %w", rev, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sealed, err := os.ReadFile(s.snapshotPath(rev))
	if err != nil {
		return nil, err
	}
	body, err := sdkstate.Open(
		ctx,
		sealed,
		sdkstate.PayloadTypeState,
		func(context.Context, *sdkstate.Ref) (sdkencrypt.Encrypter, error) {
			return s.enc, nil
		},
	)
	if err != nil {
		return nil, fmt.Errorf("local store: open %s: %w", rev, err)
	}
	return sdkstate.DecodeSnapshot(body)
}

// List returns the revs of every stored snapshot in chronological order.
func (s *Store) List(ctx context.Context) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(filepath.Join(s.dir, "snapshots"))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	const suffix = ".json.enc"
	var out []string
	for _, e := range entries {
		name := e.Name()
		if before, ok := strings.CutSuffix(name, suffix); ok {
			out = append(out, before)
		}
	}
	return sdkstate.SortRevisions(out), nil
}

// Delete removes the snapshot with the given rev. Removing a rev that
// does not exist is not an error.
func (s *Store) Delete(ctx context.Context, rev string) error {
	if err := sdkstate.ValidateRevision(rev); err != nil {
		return fmt.Errorf("local store: delete %s: %w", rev, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	err := os.Remove(s.snapshotPath(rev))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (s *Store) snapshotPath(rev string) string {
	return filepath.Join(s.dir, "snapshots", rev+".json.enc")
}

func (s *Store) currentRev() (string, error) {
	b, err := os.ReadFile(filepath.Join(s.dir, "current"))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", sdkstate.ErrNoCurrent
		}
		return "", err
	}
	return sdkstate.ParseCurrentRevision(b)
}
