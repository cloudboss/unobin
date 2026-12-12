package lsp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/lsp/protocol"
)

func TestSessionDispatchBeforeInitialization(t *testing.T) {
	session := NewSession("dev")
	uri := "file:///tmp/factory.ub"
	params, err := json.Marshal(protocol.DocumentSymbolParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: uri},
	})
	require.NoError(t, err)
	var got bytes.Buffer
	request := func(method string, params json.RawMessage) {
		t.Helper()
		_, rpcErr := session.HandleRequest(t.Context(), &protocol.RequestMessage{
			JSONRPC: "2.0", ID: protocol.NewNumberID(1), Method: method, Params: params,
		})
		fmt.Fprint(&got, method, " ")
		require.NoError(t, json.NewEncoder(&got).Encode(rpcErr))
	}
	request("textDocument/documentSymbol", params)
	request("workspace/symbol", nil)
	request("exit", nil)
	require.False(t, session.Exit())
	request("initialize", json.RawMessage("[]"))
	request("textDocument/hover", nil)
	source := ubtest.ReadValidFixture(t, "testdata/ub/diagnostics", "factory")
	require.Nil(t, openDocument(t, session, uri, 1, source))
	_, open := session.documents.Get(uri)
	fmt.Fprintln(&got, "open before initialize", open)
	request("shutdown", nil)
	require.False(t, session.Shutdown())
	request("initialize", nil)
	request("initialize", nil)
	request("textDocument/documentSymbol", params)
	require.Nil(t, openDocument(t, session, uri, 1, source))
	request("textDocument/documentSymbol", params)
	request("shutdown", nil)
	request("textDocument/documentSymbol", params)
	require.Equal(t, ubtest.ReadFixture(t, "testdata/session-initialization.txt"), got.String())
}

func initializeTestSession(t testing.TB, session *Session) {
	t.Helper()
	_, rpcErr := session.HandleRequest(t.Context(), &protocol.RequestMessage{
		JSONRPC: "2.0", ID: protocol.NewNumberID(0), Method: "initialize",
	})
	require.Nil(t, rpcErr)
	_, rpcErr = session.HandleRequest(t.Context(), &protocol.RequestMessage{
		JSONRPC: "2.0", Method: "initialized",
	})
	require.Nil(t, rpcErr)
}

func initializeTestConnection(t testing.TB, input io.Writer, output io.Reader) {
	t.Helper()
	require.NoError(t, protocol.WriteMessage(input, []byte(
		`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{}}`,
	)))
	response, err := protocol.ReadMessage(output)
	require.NoError(t, err)
	var reply struct {
		Result *protocol.InitializeResult `json:"result"`
	}
	require.NoError(t, json.Unmarshal(response, &reply))
	require.NotNil(t, reply.Result)
	require.NoError(t, protocol.WriteMessage(input, []byte(
		`{"jsonrpc":"2.0","method":"initialized","params":{}}`,
	)))
}

func TestSessionInitializeCapabilities(t *testing.T) {
	session := NewSession("dev")
	params := protocol.InitializeParams{RootURI: "file:///tmp/work"}
	body, err := json.Marshal(params)
	require.NoError(t, err)

	result, rpcErr := session.HandleRequest(context.Background(), &protocol.RequestMessage{
		JSONRPC: "2.0",
		ID:      protocol.NewNumberID(1),
		Method:  "initialize",
		Params:  body,
	})
	require.Nil(t, rpcErr)

	initialize, ok := result.(protocol.InitializeResult)
	require.True(t, ok)
	require.Equal(t, protocol.TextDocumentSyncKindFull,
		initialize.Capabilities.TextDocumentSync)
	require.True(t, initialize.Capabilities.DocumentFormattingProvider)
	require.True(t, initialize.Capabilities.DefinitionProvider)
	require.True(t, initialize.Capabilities.DocumentSymbolProvider)
	require.NotNil(t, initialize.Capabilities.CompletionProvider)
	require.Contains(t,
		initialize.Capabilities.CompletionProvider.TriggerCharacters, ".")
	require.Contains(t,
		initialize.Capabilities.CompletionProvider.TriggerCharacters, "@")
	require.Contains(t,
		initialize.Capabilities.CompletionProvider.TriggerCharacters, ":")
	require.Contains(t,
		initialize.Capabilities.CompletionProvider.TriggerCharacters, " ")
	require.True(t, initialize.Capabilities.HoverProvider)
	require.Equal(t, "unobin", initialize.ServerInfo.Name)
	require.Equal(t, "dev", initialize.ServerInfo.Version)

	encoded, err := json.Marshal(initialize)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "protocolVersion")
}

func TestServeShutdownResponseContainsNullResult(t *testing.T) {
	var input bytes.Buffer
	require.NoError(t, protocol.WriteMessage(&input, []byte(
		`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{}}`,
	)))
	require.NoError(t, protocol.WriteMessage(&input, []byte(
		`{"jsonrpc":"2.0","id":1,"method":"shutdown"}`,
	)))
	var output bytes.Buffer

	require.NoError(t, Serve(context.Background(), &input, &output, "dev"))

	reader := bufio.NewReader(&output)
	initialized, err := protocol.ReadMessage(reader)
	require.NoError(t, err)
	require.Contains(t, string(initialized), `"capabilities"`)
	payload, err := protocol.ReadMessage(reader)
	require.NoError(t, err)
	require.JSONEq(t, `{"jsonrpc":"2.0","id":1,"result":null}`, string(payload))
}

func TestServeStopsAfterExit(t *testing.T) {
	var input bytes.Buffer
	require.NoError(t, protocol.WriteMessage(&input, []byte(
		`{"jsonrpc":"2.0","method":"exit"}`,
	)))
	require.NoError(t, protocol.WriteMessage(&input, []byte(
		`{"jsonrpc":"2.0","id":99,"method":"workspace/symbol"}`,
	)))
	var output bytes.Buffer

	require.NoError(t, Serve(context.Background(), &input, &output, "dev"))

	payload, err := protocol.ReadMessage(&output)
	require.ErrorIs(t, err, io.EOF)
	require.Nil(t, payload)
}

func TestSessionInitializeSetsWorkspaceRoots(t *testing.T) {
	session := NewSession("dev")
	first := t.TempDir()
	second := t.TempDir()
	fallback := t.TempDir()
	params := protocol.InitializeParams{
		RootURI: PathToFileURI(fallback),
		WorkspaceFolders: []protocol.WorkspaceFolder{
			{URI: PathToFileURI(first), Name: "first"},
			{URI: PathToFileURI(second), Name: "second"},
		},
	}
	body, err := json.Marshal(params)
	require.NoError(t, err)

	_, rpcErr := session.HandleRequest(context.Background(), &protocol.RequestMessage{
		JSONRPC: "2.0",
		ID:      protocol.NewNumberID(1),
		Method:  "initialize",
		Params:  body,
	})
	require.Nil(t, rpcErr)
	require.Equal(t, []string{first, second}, session.projects.workspaceRoots)

	project, err := session.projects.ProjectForPath(filepath.Join(second, "loose.ub"))
	require.NoError(t, err)
	require.Equal(t, second, project.Root)
}

func TestSessionInitializeUsesRootURIWithoutWorkspaceFolders(t *testing.T) {
	session := NewSession("dev")
	root := t.TempDir()
	params := protocol.InitializeParams{RootURI: PathToFileURI(root)}
	body, err := json.Marshal(params)
	require.NoError(t, err)

	_, rpcErr := session.HandleRequest(context.Background(), &protocol.RequestMessage{
		JSONRPC: "2.0",
		ID:      protocol.NewNumberID(1),
		Method:  "initialize",
		Params:  body,
	})
	require.Nil(t, rpcErr)
	require.Equal(t, []string{root}, session.projects.workspaceRoots)
}

func TestSessionRejectsIncrementalChange(t *testing.T) {
	session := NewSession("dev")
	initializeTestSession(t, session)
	_, path, source := completionProject(t)
	uri := PathToFileURI(path)
	rpcErr := openDocument(t, session, uri, 1, source)
	require.Nil(t, rpcErr)
	editRange := protocol.Range{
		Start: protocol.Position{Line: 0, Character: 0},
		End:   protocol.Position{Line: 0, Character: 0},
	}
	params := protocol.DidChangeTextDocumentParams{
		TextDocument: protocol.VersionedTextDocumentIdentifier{URI: uri, Version: 2},
		ContentChanges: []protocol.TextDocumentContentChangeEvent{{
			Range: &editRange,
			Text:  "changed",
		}},
	}
	body, err := json.Marshal(params)
	require.NoError(t, err)

	_, rpcErr = session.HandleRequest(context.Background(), &protocol.RequestMessage{
		JSONRPC: "2.0",
		Method:  "textDocument/didChange",
		Params:  body,
	})
	require.NotNil(t, rpcErr)
	require.Equal(t, protocol.ErrorCodeInvalidParams, rpcErr.Code)
	doc, ok := session.documents.Get(uri)
	require.True(t, ok)
	require.Equal(t, source, doc.Text)
}

func TestSessionDidSaveInvalidatesProjectCache(t *testing.T) {
	session := NewSession("dev")
	initializeTestSession(t, session)
	root := writeUBProject(t, nil, nil)
	factoryPath := filepath.Join(root, "factory.ub")
	projectPath := filepath.Join(root, "project.ub")
	first, err := session.projects.ProjectForPath(factoryPath)
	require.NoError(t, err)

	params := protocol.DidSaveTextDocumentParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: PathToFileURI(projectPath)},
	}
	body, err := json.Marshal(params)
	require.NoError(t, err)
	_, rpcErr := session.HandleRequest(context.Background(), &protocol.RequestMessage{
		JSONRPC: "2.0",
		Method:  "textDocument/didSave",
		Params:  body,
	})
	require.Nil(t, rpcErr)

	second, err := session.projects.ProjectForPath(factoryPath)
	require.NoError(t, err)
	require.NotSame(t, first, second)
}

func TestSessionWatchedFilesInvalidateProjectCache(t *testing.T) {
	session := NewSession("dev")
	initializeTestSession(t, session)
	root := writeUBProject(t, nil, nil)
	factoryPath := filepath.Join(root, "factory.ub")
	projectPath := filepath.Join(root, "project.ub")
	first, err := session.projects.ProjectForPath(factoryPath)
	require.NoError(t, err)

	params := protocol.DidChangeWatchedFilesParams{
		Changes: []protocol.FileEvent{{
			URI:  PathToFileURI(projectPath),
			Type: protocol.FileChangeTypeChanged,
		}},
	}
	body, err := json.Marshal(params)
	require.NoError(t, err)
	_, rpcErr := session.HandleRequest(context.Background(), &protocol.RequestMessage{
		JSONRPC: "2.0",
		Method:  "workspace/didChangeWatchedFiles",
		Params:  body,
	})
	require.Nil(t, rpcErr)

	second, err := session.projects.ProjectForPath(factoryPath)
	require.NoError(t, err)
	require.NotSame(t, first, second)
}

func TestSessionDidSavePreservesUnrelatedProjectCache(t *testing.T) {
	session := NewSession("dev")
	initializeTestSession(t, session)
	rootA := writeUBProject(t, nil, nil)
	rootB := writeUBProject(t, nil, nil)
	factoryA := filepath.Join(rootA, "factory.ub")
	factoryB := filepath.Join(rootB, "factory.ub")
	firstA, err := session.projects.ProjectForPath(factoryA)
	require.NoError(t, err)
	firstB, err := session.projects.ProjectForPath(factoryB)
	require.NoError(t, err)

	params := protocol.DidSaveTextDocumentParams{
		TextDocument: protocol.TextDocumentIdentifier{
			URI: PathToFileURI(filepath.Join(rootA, "project.ub")),
		},
	}
	body, err := json.Marshal(params)
	require.NoError(t, err)
	_, rpcErr := session.HandleRequest(context.Background(), &protocol.RequestMessage{
		JSONRPC: "2.0",
		Method:  "textDocument/didSave",
		Params:  body,
	})
	require.Nil(t, rpcErr)

	secondA, err := session.projects.ProjectForPath(factoryA)
	require.NoError(t, err)
	secondB, err := session.projects.ProjectForPath(factoryB)
	require.NoError(t, err)
	require.NotSame(t, firstA, secondA)
	require.Same(t, firstB, secondB)
}

func TestSessionShutdown(t *testing.T) {
	session := NewSession("dev")
	initializeTestSession(t, session)
	result, rpcErr := session.HandleRequest(context.Background(), &protocol.RequestMessage{
		JSONRPC: "2.0",
		ID:      protocol.NewNumberID(1),
		Method:  "shutdown",
	})
	require.Nil(t, rpcErr)
	require.Nil(t, result)
	require.True(t, session.Shutdown())
}

func TestSessionRejectsRequestsAfterShutdown(t *testing.T) {
	session := NewSession("dev")
	initializeTestSession(t, session)
	_, rpcErr := session.HandleRequest(context.Background(), &protocol.RequestMessage{
		JSONRPC: "2.0",
		ID:      protocol.NewNumberID(1),
		Method:  "shutdown",
	})
	require.Nil(t, rpcErr)

	_, rpcErr = session.HandleRequest(context.Background(), &protocol.RequestMessage{
		JSONRPC: "2.0",
		ID:      protocol.NewNumberID(2),
		Method:  "textDocument/definition",
	})
	require.NotNil(t, rpcErr)
	require.Equal(t, protocol.ErrorCodeInvalidRequest, rpcErr.Code)

	result, rpcErr := session.HandleRequest(context.Background(), &protocol.RequestMessage{
		JSONRPC: "2.0",
		Method:  "exit",
	})
	require.Nil(t, rpcErr)
	require.Nil(t, result)
	require.True(t, session.Exit())
}

func TestSessionUnknownMethod(t *testing.T) {
	session := NewSession("dev")
	initializeTestSession(t, session)
	_, rpcErr := session.HandleRequest(context.Background(), &protocol.RequestMessage{
		JSONRPC: "2.0",
		ID:      protocol.NewNumberID(1),
		Method:  "workspace/symbol",
	})
	require.NotNil(t, rpcErr)
	require.Equal(t, protocol.ErrorCodeMethodNotFound, rpcErr.Code)
}

func TestSessionDidCloseSerializesDiagnosticsPublish(t *testing.T) {
	uri := PathToFileURI(filepath.Join(t.TempDir(), "factory.ub"))
	session := NewSession("dev")
	initializeTestSession(t, session)
	doc, err := session.documents.Open(uri, 1, "bad")
	require.NoError(t, err)
	analysis := &documentAnalysis{
		document:          doc,
		dependencyVersion: session.dependencyVersion,
		diagnostics: []protocol.Diagnostic{{
			Message: "stale error",
		}},
	}

	var mu sync.Mutex
	var published []protocol.PublishDiagnosticsParams
	session.SetSender(func(method string, params any) error {
		if method == "textDocument/publishDiagnostics" {
			mu.Lock()
			published = append(published, params.(protocol.PublishDiagnosticsParams))
			mu.Unlock()
		}
		return nil
	})

	closeParams, err := json.Marshal(protocol.DidCloseTextDocumentParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: uri},
	})
	require.NoError(t, err)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		session.publishAnalyzedDiagnostics(t.Context(), analysis)
	}()
	go func() {
		defer wg.Done()
		_, rpcErr := session.HandleRequest(t.Context(), &protocol.RequestMessage{
			JSONRPC: "2.0",
			Method:  "textDocument/didClose",
			Params:  closeParams,
		})
		require.Nil(t, rpcErr)
	}()
	wg.Wait()

	require.NotEmpty(t, published)
	last := published[len(published)-1]
	require.Empty(t, last.Diagnostics,
		"final diagnostics after didClose must be empty, got %+v", published)
}

func TestSessionDidChangeWatchedFilesSkipsNonFileURIs(t *testing.T) {
	session := NewSession("dev")
	initializeTestSession(t, session)
	root := writeUBProject(t, nil, nil)
	projectPath := filepath.Join(root, "project.ub")
	factoryPath := filepath.Join(root, "factory.ub")
	first, err := session.projects.ProjectForPath(factoryPath)
	require.NoError(t, err)

	params, err := json.Marshal(protocol.DidChangeWatchedFilesParams{
		Changes: []protocol.FileEvent{
			{URI: "untitled:Untitled-1", Type: protocol.FileChangeTypeChanged},
			{URI: PathToFileURI(projectPath), Type: protocol.FileChangeTypeChanged},
		},
	})
	require.NoError(t, err)
	_, rpcErr := session.HandleRequest(t.Context(), &protocol.RequestMessage{
		JSONRPC: "2.0",
		Method:  "workspace/didChangeWatchedFiles",
		Params:  params,
	})
	require.Nil(t, rpcErr)

	second, err := session.projects.ProjectForPath(factoryPath)
	require.NoError(t, err)
	require.NotSame(t, first, second)
}
