package lsp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/deps"
)

func collectURIDiagnostics(t *testing.T, sent *[]sentNotification, uri string) (string, bool) {
	t.Helper()
	var (
		result string
		found  bool
	)
	for _, msg := range *sent {
		update := requirePublishDiagnostics(t, msg)
		if update.URI == uri {
			result = strings.Join(diagnosticMessages(update.Diagnostics), "\n")
			found = true
		}
	}
	*sent = nil
	return result, found
}

func TestUnsavedNestedProjectMarkerOpenEditAndClose(t *testing.T) {
	root, path, text, library := definitionProject(t)
	session, sent := newDiagnosticSession(t)
	initializeTestSession(t, session)
	session.projects = NewProjectCache(root)

	uri := PathToFileURI(path)
	require.Nil(t, openDocument(t, session, uri, 1, text))
	initial, found := collectURIDiagnostics(t, sent, uri)
	require.True(t, found)
	require.Empty(t, initial)

	marker := filepath.Join(filepath.Dir(library), "project.ub")
	markerURI := PathToFileURI(marker)
	body, err := os.ReadFile(filepath.Join(root, "project.ub"))
	require.NoError(t, err)

	require.Nil(t, openDocument(t, session, markerURI, 1, string(body)))
	onOpen, found := collectURIDiagnostics(t, sent, uri)
	require.True(t, found)
	assert.Contains(t, onOpen, "crosses nested project")

	require.Nil(t, changeDocument(t, session, uri, 2, text+"\n"))
	onEdit, found := collectURIDiagnostics(t, sent, uri)
	require.True(t, found)
	assert.Equal(t, onOpen, onEdit)

	// Closing the unsaved marker clears the nested-project diagnostic.
	require.Nil(t, closeDocument(t, session, markerURI))
	onClose, found := collectURIDiagnostics(t, sent, uri)
	require.True(t, found)
	assert.Empty(t, onClose)
}

func TestUnsavedNestedProjectMarkerAffectsSubdirectoryImport(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, deps.WriteProject(filepath.Join(root, deps.ProjectFileName), &deps.Project{
		Requires: map[deps.Dependency]deps.Requirement{},
		Replace:  map[deps.Dependency]string{},
	}))
	factorySource := ubtest.ReadValidFixture(t, "testdata/ub/unsaved-boundary", "sub-factory")
	factoryPath := filepath.Join(root, "factory.ub")
	require.NoError(t, os.WriteFile(factoryPath, []byte(factorySource), 0o644))

	subDir := filepath.Join(root, "bundle", "sub")
	require.NoError(t, os.MkdirAll(subDir, 0o755))
	libSource := ubtest.ReadValidFixture(t, "testdata/ub/unsaved-boundary", "sub-library")
	require.NoError(t, os.WriteFile(filepath.Join(subDir, "library.ub"), []byte(libSource), 0o644))

	session, sent := newDiagnosticSession(t)
	initializeTestSession(t, session)
	session.projects = NewProjectCache(root)

	uri := PathToFileURI(factoryPath)
	require.Nil(t, openDocument(t, session, uri, 1, factorySource))
	initial, found := collectURIDiagnostics(t, sent, uri)
	require.True(t, found)
	require.Empty(t, initial)

	marker := filepath.Join(root, "bundle", "project.ub")
	markerURI := PathToFileURI(marker)
	body, err := os.ReadFile(filepath.Join(root, "project.ub"))
	require.NoError(t, err)

	require.Nil(t, openDocument(t, session, markerURI, 1, string(body)))
	onOpen, found := collectURIDiagnostics(t, sent, uri)
	require.True(t, found)
	assert.Contains(t, onOpen, "crosses nested project")

	require.Nil(t, closeDocument(t, session, markerURI))
	onClose, found := collectURIDiagnostics(t, sent, uri)
	require.True(t, found)
	assert.Empty(t, onClose)
}
