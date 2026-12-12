package ownedoutput

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/cloudboss/unobin/pkg/filechange"
)

func (g Generator) CheckBinary(dir, name string) error {
	path := filepath.Join(dir, name)
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("inspect factory binary: %w", err)
	}
	m, err := readManifest(dir, g)
	if err != nil {
		return fmt.Errorf("refuse to replace %q: %w", path, err)
	}
	return checkBinary(path, m.Binaries[name])
}

func (g Generator) PublishBinary(dir, name, staged string) ([]filechange.Change, error) {
	dir = filepath.Clean(dir)
	if err := validatePath(name); err != nil || strings.Contains(name, "/") {
		return nil, fmt.Errorf("invalid binary name %q", name)
	}
	digest, err := binaryDigest(staged)
	if err != nil {
		return nil, fmt.Errorf("read staged binary: %w", err)
	}
	before, err := readOutput(filepath.Join(dir, ManifestName))
	if err != nil {
		return nil, err
	}
	if !before.exists {
		return nil, fmt.Errorf("missing ownership manifest in %s", dir)
	}
	m, err := readManifest(dir, g)
	if err != nil {
		return nil, err
	}
	for _, file := range m.Files {
		if file.Path == name {
			return nil, fmt.Errorf("binary %q conflicts with a generated file", name)
		}
	}
	if m.Binaries == nil {
		m.Binaries = make(map[string]string)
	}
	expected := m.Binaries[name]
	m.Binaries[name] = digest
	body, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	body = append(body, '\n')
	b := batch{before: map[string]output{ManifestName: before}}
	if !bytes.Equal(before.content, body) {
		b.updates = []update{{path: ManifestName, content: body, mode: 0o644}}
	}

	// Keep the executable in place until the last rename. A failed check or
	// rename restores the previous manifest through the same batch.
	var binary filechange.Change
	b.finish = func() error {
		path := filepath.Join(dir, name)
		if err := checkBinary(path, expected); err != nil {
			return err
		}
		var err error
		binary, err = filechange.PublishFile(staged, path)
		return err
	}
	changes, err := b.publish(dir, os.Rename)
	if err != nil {
		return changes, err
	}
	return append(changes, binary), nil
}

func checkBinary(path, expected string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect factory binary: %w", err)
	}
	if expected != "" && info.Mode().IsRegular() {
		digest, err := binaryDigest(path)
		if err != nil {
			return fmt.Errorf("read factory binary: %w", err)
		}
		if digest == expected {
			return nil
		}
	}
	return fmt.Errorf("refuse to replace %q: expected a generated factory binary", path)
}

func binaryDigest(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("binary is not a regular file: %s", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
