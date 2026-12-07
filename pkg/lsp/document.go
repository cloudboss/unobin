package lsp

import (
	"fmt"
	"net/url"
	"path/filepath"
)

// Document is the open-text state for one LSP text document.
type Document struct {
	URI     string
	Path    string
	Version int32
	Text    string
	Lines   []LineInfo
}

// LineInfo records byte offsets for one logical line.
type LineInfo struct {
	Start int
	End   int
}

// DocumentStore tracks open documents by URI.
type DocumentStore struct {
	documents map[string]*Document
}

// NewDocumentStore returns an empty document store.
func NewDocumentStore() *DocumentStore {
	return &DocumentStore{documents: make(map[string]*Document)}
}

// Open stores a full text document snapshot.
func (s *DocumentStore) Open(uri string, version int32, text string) (*Document, error) {
	doc, err := newDocument(uri, version, text)
	if err != nil {
		return nil, err
	}
	s.documents[uri] = doc
	return doc, nil
}

// Change replaces an open document with a full text snapshot.
func (s *DocumentStore) Change(uri string, version int32, text string) (*Document, error) {
	if _, ok := s.documents[uri]; !ok {
		return nil, fmt.Errorf("document is not open: %s", uri)
	}
	doc, err := newDocument(uri, version, text)
	if err != nil {
		return nil, err
	}
	s.documents[uri] = doc
	return doc, nil
}

// Close removes an open document snapshot.
func (s *DocumentStore) Close(uri string) {
	delete(s.documents, uri)
}

// Get returns an open document snapshot by URI.
func (s *DocumentStore) Get(uri string) (*Document, bool) {
	doc, ok := s.documents[uri]
	return doc, ok
}

// FileURIToPath converts a file URI to a local path.
func FileURIToPath(rawURI string) (string, error) {
	u, err := url.Parse(rawURI)
	if err != nil {
		return "", fmt.Errorf("parse document URI: %w", err)
	}
	if u.Scheme != "file" {
		return "", fmt.Errorf("unsupported document URI scheme: %s", u.Scheme)
	}
	if u.Host != "" && u.Host != "localhost" {
		return "", fmt.Errorf("unsupported file URI host: %s", u.Host)
	}
	if u.Path == "" {
		return "", fmt.Errorf("file URI has no path")
	}
	return filepath.FromSlash(u.Path), nil
}

// PathToFileURI converts a local path to a file URI.
func PathToFileURI(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = filepath.Clean(path)
	}
	return (&url.URL{Scheme: "file", Path: filepath.ToSlash(abs)}).String()
}

func newDocument(uri string, version int32, text string) (*Document, error) {
	path, err := FileURIToPath(uri)
	if err != nil {
		return nil, err
	}
	return &Document{
		URI:     uri,
		Path:    path,
		Version: version,
		Text:    text,
		Lines:   buildLineInfo(text),
	}, nil
}

func buildLineInfo(text string) []LineInfo {
	lines := make([]LineInfo, 0, 1)
	start := 0
	for i := 0; i < len(text); i++ {
		switch text[i] {
		case '\n':
			lines = append(lines, LineInfo{Start: start, End: i})
			start = i + 1
		case '\r':
			lines = append(lines, LineInfo{Start: start, End: i})
			if i+1 < len(text) && text[i+1] == '\n' {
				i++
			}
			start = i + 1
		}
	}
	return append(lines, LineInfo{Start: start, End: len(text)})
}
