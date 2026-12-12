package lsp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/lsp/protocol"
	"github.com/cloudboss/unobin/pkg/resolve"
	"github.com/cloudboss/unobin/pkg/typecheck"
)

func TestUnsavedImportedLibrary(t *testing.T) {
	const dir = "testdata/ub/open-library/valid"
	ubtest.Run(t, dir, func(_ string, renamed []byte) (string, []string) {
		root, path, text, library := definitionProject(t)
		session := NewSession("dev")
		initializeTestSession(t, session)
		sent := make(chan protocol.PublishDiagnosticsParams, 8)
		session.SetSender(func(_ string, params any) error {
			sent <- params.(protocol.PublishDiagnosticsParams)
			return nil
		})
		session.projects = NewProjectCache(root)
		session.startDiagnosticWorkers(t.Context(), 2)
		defer func() { require.NoError(t, session.closeDiagnosticWorkers()) }()
		uri := PathToFileURI(path)
		libURI := PathToFileURI(library)
		var got strings.Builder
		updates := func(event, changedURI string) {
			t.Helper()
			var uris []string
			for range 2 {
				update := nextSessionDiagnostics(t, sent)
				uris = append(uris, update.URI)
				if update.URI == uri {
					require.NotNil(t, update.Version)
					require.Equal(t, int32(1), *update.Version)
					fmt.Fprintln(&got, event, diagnosticMessages(update.Diagnostics))
				}
			}
			require.ElementsMatch(t, []string{uri, changedURI}, uris)
		}
		definition := func() {
			t.Helper()
			pos := positionInText(text, "bundle.web", "web")
			result, err := requestDefinition(t, session, uri, pos)
			require.Nil(t, err)
			for _, loc := range result.([]protocol.Location) {
				require.Equal(t, libURI, loc.URI)
				start, end := loc.Range.Start, loc.Range.End
				fmt.Fprintf(&got, "definition %d:%d-%d:%d\n",
					start.Line, start.Character, end.Line, end.Character)
			}
		}
		moved := ubtest.ReadValidFixture(t, "testdata/ub/definition", "reordered")
		require.Nil(t, openDocument(t, session, libURI, 1, moved))
		require.Nil(t, openDocument(t, session, uri, 1, text))
		updates("open", libURI)
		definition()
		require.Nil(t, changeDocument(t, session, libURI, 2, string(renamed)))
		updates("change", libURI)
		extraURI := PathToFileURI(filepath.Join(filepath.Dir(library), "web.ub"))
		extra := ubtest.ReadValidFixture(t, "testdata/ub/definition", "web")
		require.Nil(t, openDocument(t, session, extraURI, 1, extra))
		updates("new file", extraURI)
		require.Nil(t, closeDocument(t, session, extraURI))
		updates("close new file", extraURI)
		require.Nil(t, closeDocument(t, session, libURI))
		updates("close", libURI)
		definition()
		return got.String(), nil
	})
}

func TestWatchedLibraryCreationUpdatesImporter(t *testing.T) {
	root, path, text, library := definitionProject(t)
	moved := filepath.Join(root, "elsewhere")
	require.NoError(t, os.Rename(filepath.Dir(library), moved))
	session, sent := newDiagnosticSession(t)
	initializeTestSession(t, session)
	session.projects = NewProjectCache(root)
	uri := PathToFileURI(path)
	require.Nil(t, openDocument(t, session, uri, 1, text))
	first := requirePublishDiagnostics(t, (*sent)[0])
	require.NotEmpty(t, first.Diagnostics)
	*sent = nil
	require.NoError(t, os.Rename(moved, filepath.Dir(library)))
	require.Nil(t, session.invalidateAndPublish(t.Context(), []string{library}))
	var got strings.Builder
	for _, msg := range *sent {
		update := requirePublishDiagnostics(t, msg)
		require.Equal(t, uri, update.URI)
		fmt.Fprintln(&got, diagnosticMessages(update.Diagnostics))
	}
	want, err := os.ReadFile("testdata/created-library.txt")
	require.NoError(t, err)
	require.Equal(t, string(want), got.String())
}

func TestUnrelatedSaveReusesSemanticChecks(t *testing.T) {
	session, updates, remote, _, path, text := semanticEditorSession(t)
	require.Nil(t, openDocument(t, session, PathToFileURI(path), 1, text))
	require.Empty(t, nextSessionDiagnostics(t, updates).Diagnostics)
	before := remote.calls.Load()
	require.Positive(t, before)
	unrelated := filepath.Join(filepath.Dir(path), "sibling", "other.ub")
	require.NoError(t, os.MkdirAll(filepath.Dir(unrelated), 0o755))
	require.NoError(t, os.WriteFile(unrelated, []byte(text), 0o644))
	params, err := json.Marshal(protocol.DidChangeWatchedFilesParams{
		Changes: []protocol.FileEvent{{
			URI: PathToFileURI(unrelated), Type: protocol.FileChangeTypeChanged,
		}, {
			URI:  PathToFileURI(filepath.Join(t.TempDir(), "other.ub")),
			Type: protocol.FileChangeTypeChanged,
		}},
	})
	require.NoError(t, err)
	_, rpcErr := session.HandleRequest(t.Context(), &protocol.RequestMessage{
		JSONRPC: "2.0", Method: "workspace/didChangeWatchedFiles", Params: params,
	})
	require.Nil(t, rpcErr)
	want, err := os.ReadFile("testdata/unrelated-watch.txt")
	require.NoError(t, err)
	got := fmt.Sprintf("cache lookups %d\ndiagnostics %d\n",
		remote.calls.Load()-before, len(updates))
	require.Equal(t, string(want), got)
}

func TestSessionFeaturesReuseCheckedImports(t *testing.T) {
	session, updates, remote, _, path, text := semanticEditorSession(t)
	uri := PathToFileURI(path)
	require.Nil(t, openDocument(t, session, uri, 1, text))
	require.Empty(t, nextSessionDiagnostics(t, updates).Diagnostics)
	before := remote.calls.Load()
	require.Positive(t, before)
	for range 3 {
		hover, rpcErr := requestHover(t, session, uri,
			positionInText(text, "local.value", "value"))
		require.Nil(t, rpcErr)
		require.Equal(t, "local value: string", hover.(*protocol.Hover).Contents.Value)
		hover, rpcErr = requestHover(t, session, uri,
			positionInText(text, "data-source.first.result", "result"))
		require.Nil(t, rpcErr)
		require.Equal(t, "result: string", hover.(*protocol.Hover).Contents.Value)
		completion, rpcErr := requestCompletion(t, session, uri,
			OffsetToLSP(text, strings.Index(text, "query: local.value")+len("query: ")))
		require.Nil(t, rpcErr)
		requireOnlyCompletionLabels(t, completion.(protocol.CompletionList), "value")
		doc, ok := session.documents.Get(uri)
		require.True(t, ok)
		analysis := session.analysisFor(doc)
		body := &analysis.file.Factory.Body
		items, err := valueCompletionItems(path, body, typecheck.TString(),
			analysis.declarationsFor(body), session.projects)
		require.NoError(t, err)
		requireOnlyCompletionLabels(t, completionList(items), "input.query", "local.value")
	}
	require.Equal(t, before, remote.calls.Load())
}

func TestSessionDependencyChangeRefreshesInferredTypes(t *testing.T) {
	session, updates, _, cacheRoot, path, text := semanticEditorSession(t)
	uri := PathToFileURI(path)
	require.Nil(t, openDocument(t, session, uri, 1, text))
	require.Empty(t, nextSessionDiagnostics(t, updates).Diagnostics)
	pos := positionInText(text, "local.value", "value")
	hover, rpcErr := requestHover(t, session, uri, pos)
	require.Nil(t, rpcErr)
	require.Equal(t, "local value: string", hover.(*protocol.Hover).Contents.Value)
	provider := filepath.Join(cacheRoot, "imports", "example.com/definition", "abc123", "library.go")
	before, err := os.ReadFile(provider)
	require.NoError(t, err)
	after := strings.Replace(string(before), "Result string", "Result bool", 1)
	require.NotEqual(t, string(before), after)
	require.NoError(t, os.WriteFile(provider, []byte(after), 0o644))
	hover, rpcErr = requestHover(t, session, uri, pos)
	require.Nil(t, rpcErr)
	require.Equal(t, "local value: string", hover.(*protocol.Hover).Contents.Value)
	params, err := json.Marshal(protocol.DidChangeWatchedFilesParams{
		Changes: []protocol.FileEvent{{URI: PathToFileURI(provider),
			Type: protocol.FileChangeTypeChanged}},
	})
	require.NoError(t, err)
	_, rpcErr = session.HandleRequest(context.Background(), &protocol.RequestMessage{
		JSONRPC: "2.0", Method: "workspace/didChangeWatchedFiles", Params: params,
	})
	require.Nil(t, rpcErr)
	publication := nextSessionDiagnostics(t, updates)
	require.Equal(t, int32(1), *publication.Version)
	require.NotEmpty(t, publication.Diagnostics)
	hover, rpcErr = requestHover(t, session, uri, pos)
	require.Nil(t, rpcErr)
	require.Equal(t, "local value: boolean", hover.(*protocol.Hover).Contents.Value)
	doc, ok := session.documents.Get(uri)
	require.True(t, ok)
	analysis := session.analysisFor(doc)
	body := &analysis.file.Factory.Body
	items, err := valueCompletionItems(path, body, typecheck.TString(),
		analysis.declarationsFor(body), session.projects)
	require.NoError(t, err)
	requireOnlyCompletionLabels(t, completionList(items), "input.query")
}

func semanticEditorSession(t *testing.T) (
	*Session, <-chan protocol.PublishDiagnosticsParams, *countedEditorRemote, string, string, string,
) {
	t.Helper()
	root, path, _, cacheRoot := cachedGoDefinitionProject(t)
	text := ubtest.ReadValidFixture(t, "testdata/ub/analysis", "imported-local-types")
	require.NoError(t, os.WriteFile(path, []byte(text), 0o644))
	remote := &countedEditorRemote{source: &resolve.RemoteResolver{CacheRoot: cacheRoot}}
	session := NewSession("dev")
	initializeTestSession(t, session)
	session.projects = newProjectCacheWithRemote(root, func() (cachedRemoteSource, error) {
		return remote, nil
	})
	updates := make(chan protocol.PublishDiagnosticsParams, 8)
	session.SetSender(func(_ string, params any) error {
		updates <- params.(protocol.PublishDiagnosticsParams)
		return nil
	})
	return session, updates, remote, cacheRoot, path, text
}

type countedEditorRemote struct {
	source cachedRemoteSource
	calls  atomic.Int64
}

func (r *countedEditorRemote) CachedSource(
	ref *resolve.RemoteImport, commit string,
) (*resolve.Source, bool, error) {
	r.calls.Add(1)
	return r.source.CachedSource(ref, commit)
}
