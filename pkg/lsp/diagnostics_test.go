package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/deps"
	"github.com/cloudboss/unobin/pkg/goschema"
	"github.com/cloudboss/unobin/pkg/lang/parse"
	"github.com/cloudboss/unobin/pkg/lsp/protocol"
	"github.com/cloudboss/unobin/pkg/resolve"
)

func TestDiagnosticFromSingleParseError(t *testing.T) {
	err := parse.Errorf(parse.ErrParse, parse.Position{
		File: "factory.ub", Line: 1, Column: 2, Offset: 1,
	}, "expected value")

	got := DiagnosticsForError("xx", err)
	require.Len(t, got, 1)
	require.Equal(t, protocol.DiagnosticSeverityError, got[0].Severity)
	require.Equal(t, "unobin", got[0].Source)
	require.Equal(t, "parse: expected value", got[0].Message)
	require.Equal(t, protocol.Position{Line: 0, Character: 1}, got[0].Range.Start)
	require.Equal(t, got[0].Range.Start, got[0].Range.End)
}

func TestDiagnosticsFromErrorListPreserveSourceOrder(t *testing.T) {
	errs := parse.NewErrorList(0)
	errs.Addf(parse.ErrSchema, parse.Position{File: "factory.ub", Line: 2, Column: 1, Offset: 4},
		"second")
	errs.Addf(parse.ErrSchema, parse.Position{File: "factory.ub", Line: 1, Column: 1, Offset: 0},
		"first")

	got := DiagnosticsForError("abc\ndef", errs)
	require.Len(t, got, 2)
	require.Equal(t, []string{"schema: first", "schema: second"}, diagnosticMessages(got))
}

func TestDiagnosticsForJoinedErrorsPreservesAllErrors(t *testing.T) {
	first := parse.Errorf(parse.ErrType, parse.Position{
		File: "factory.ub", Line: 1, Column: 1, Offset: 0,
	}, "first error")
	secondList := parse.NewErrorList(0)
	secondList.Addf(parse.ErrSchema, parse.Position{
		File: "factory.ub", Line: 2, Column: 1, Offset: 4,
	}, "second error")
	third := errors.New("plain error")

	got := DiagnosticsForError("abc\ndef", errors.Join(first, secondList, third))
	require.Len(t, got, 3)
	require.Equal(t,
		[]string{"type: first error", "schema: second error", "plain error"},
		diagnosticMessages(got),
	)
}

func TestDiagnosticsFixtures(t *testing.T) {
	ubtest.Run(t, "testdata/ub/diagnostics", func(name string, src []byte) (string, []string) {
		diags := diagnosticsForFixture(t, name, string(src))
		return "", diagnosticMessages(diags)
	}, ubtest.Substring())
}

func TestDiagnosticsUseCachedGoSchema(t *testing.T) {
	source := readDiagnosticFixture(t, "invalid/go-field-typo")

	diags := diagnosticsForDefinitionFixture(t, source)

	require.NotEmpty(t, diags)
	require.Contains(t, strings.Join(diagnosticMessages(diags), "\n"), "unknown-field")
}

func TestDiagnosticsNoFetchStillIgnoresUncachedRemote(t *testing.T) {
	source := readDiagnosticFixture(t, "invalid/missing-remote")

	diags := diagnosticsForMissingRemoteFixture(t, source)

	require.Empty(t, diags)
}

func TestDiagnosticsRecheckCachedLibraryMetadataAndSchema(t *testing.T) {
	root, path, _, cacheRoot := cachedGoDefinitionProject(t)
	source := readDiagnosticFixture(t, "valid/library-api")
	require.NoError(t, os.WriteFile(path, []byte(source), 0o644))
	projects := newProjectCacheWithRemote(root, func() (cachedRemoteSource, error) {
		return &resolve.RemoteResolver{CacheRoot: cacheRoot}, nil
	})
	require.Empty(t, DiagnosticsForTextWithProjects(path, source, projects))
	libraryPath := filepath.Join(
		cacheRoot, "imports", "example.com/definition", "abc123", "library.go")
	body, err := os.ReadFile(libraryPath)
	require.NoError(t, err)
	newer := strings.ReplaceAll(string(body), `RequiredAPI: "1.0"`, `RequiredAPI: "1.3"`)
	require.NoError(t, os.WriteFile(libraryPath, []byte(newer), 0o644))
	diags := DiagnosticsForTextWithProjects(path, source, projects)
	require.Contains(t, strings.Join(diagnosticMessages(diags), "\n"), "required library API 1.3")

	require.NoError(t, os.WriteFile(libraryPath, body, 0o644))
	require.Empty(t, DiagnosticsForTextWithProjects(path, source, projects))
	updated := strings.ReplaceAll(string(body), "Endpoint shared.Endpoint", "Address shared.Endpoint")
	require.NotEqual(t, string(body), updated)
	require.NoError(t, os.WriteFile(libraryPath, []byte(updated), 0o644))
	diags = DiagnosticsForTextWithProjects(path, source, projects)
	require.Equal(t, []string{`resolve: unknown field "endpoint" on def.server`},
		diagnosticMessages(diags))
}

func TestDiagnosticsUseSchemaRootsForLibraryConfigTypes(t *testing.T) {
	source := readDiagnosticFixture(t, "invalid/go-config-field-type")

	diags := diagnosticsForConfigFieldTypeFixture(t, source)

	require.NotEmpty(t, diags)
	require.Contains(t, strings.Join(diagnosticMessages(diags), "\n"),
		"type mismatch: expected string, got integer")
}

func TestDiagnosticsReadLibraryConfigurationSchemaDependency(t *testing.T) {
	source := readDiagnosticFixture(t, "valid/schema-config-split")

	diags := diagnosticsForConfigSchemaDependencyFixture(t, source)

	require.Empty(t, diags)
}

func TestDiagnosticsReportLiteralConstraints(t *testing.T) {
	source := ubtest.ReadFixture(t,
		"testdata/ub/diagnostics/invalid/literal-constraint.ub")

	diags := diagnosticsForLiteralConstraintFixture(t, source)

	require.NotEmpty(t, diags)
	messages := strings.Join(diagnosticMessages(diags), "\n")
	require.Contains(t, messages, "expected exactly one to be set")
	require.Contains(t, messages, "expected at most one to be set")
}

func TestDiagnosticsReportForEachNesting(t *testing.T) {
	source := ubtest.ReadFixture(t,
		"testdata/ub/diagnostics/invalid/nested-for-each.ub")

	diags := diagnosticsForNestedForEachFixture(t, source)

	require.NotEmpty(t, diags)
	require.Contains(t, strings.Join(diagnosticMessages(diags), "\n"),
		"@for-each inside a @for-each composite is not supported")
}

func TestDiagnosticsCheckLibraryFiles(t *testing.T) {
	source := ubtest.ReadFixture(t,
		"testdata/ub/diagnostics/invalid/library-file-semantic-error.ub")

	diags := diagnosticsForLibraryFixture(t, source)

	require.NotEmpty(t, diags)
	require.Contains(t, strings.Join(diagnosticMessages(diags), "\n"),
		"library \"missing\" is not imported")
}

func TestDiagnosticsReportMissingAssetSource(t *testing.T) {
	ubtest.RequireInvalidFixtureGoldens(t, "testdata/ub/assets")
	root := writeUBProject(t, nil, nil)
	source := ubtest.ReadInvalidFixture(t, "testdata/ub/assets", "missing-source")
	path := filepath.Join(root, "factory.ub")
	require.NoError(t, os.WriteFile(path, []byte(source), 0o644))

	diags := DiagnosticsForTextWithProjects(path, source, NewProjectCache(root))

	require.Equal(t, []string{
		`asset "missing" source "./data/missing.txt": ` +
			"capture data/missing.txt: file does not exist",
	}, diagnosticMessages(diags))
}

func TestDiagnosticsUnsavedAssetBufferDefersFilesystemChecks(t *testing.T) {
	source := ubtest.ReadValidFixture(t, "testdata/ub/assets", "factory")
	path := filepath.Join(t.TempDir(), "factory.ub")

	require.Empty(t, DiagnosticsForText(path, source))
}

func TestDiagnosticsUnsavedAssetBufferKeepsStructuralChecks(t *testing.T) {
	source := ubtest.ReadInvalidFixture(t, "testdata/ub/assets", "second-selection")
	path := filepath.Join(t.TempDir(), "factory.ub")

	diags := DiagnosticsForText(path, source)

	require.Contains(t, strings.Join(diagnosticMessages(diags), "\n"),
		"asset.tree accepts only one internal entry selection")
}

func TestDiagnosticsUnsavedAssetBufferRejectsUnknownName(t *testing.T) {
	source := ubtest.ReadInvalidFixture(t, "testdata/ub/assets", "unknown-asset")
	path := filepath.Join(t.TempDir(), "factory.ub")

	diags := DiagnosticsForText(path, source)

	require.Contains(t, strings.Join(diagnosticMessages(diags), "\n"),
		`unknown asset "missing"`)
}

func BenchmarkDiagnosticsForTextWithProjectsLargeFactory(b *testing.B) {
	root, sourcePath, source := largeDiagnosticProject(b, 500)
	cache := NewProjectCache(root)

	b.ReportAllocs()
	for b.Loop() {
		diags := DiagnosticsForTextWithProjects(sourcePath, source, cache)
		if len(diags) > 0 {
			b.Fatalf("unexpected diagnostics: %v", diagnosticMessages(diags))
		}
	}
}

func TestSessionDidOpenPublishesParseDiagnostic(t *testing.T) {
	session, sent := newDiagnosticSession(t)
	initializeTestSession(t, session)
	src := ubtest.ReadFixture(t, "testdata/ub/diagnostics/invalid/parse-error.ub")

	rpcErr := openDocument(t, session, "file:///tmp/factory.ub", 1, src)
	require.Nil(t, rpcErr)
	require.Len(t, *sent, 1)
	params := requirePublishDiagnostics(t, (*sent)[0])
	require.Len(t, params.Diagnostics, 1)
	require.Equal(t, protocol.DiagnosticSeverityError, params.Diagnostics[0].Severity)
	require.Equal(t, "unobin", params.Diagnostics[0].Source)
	require.Contains(t, params.Diagnostics[0].Message, "parse:")
}

func TestSessionDidOpenPublishesSchemaDiagnostic(t *testing.T) {
	session, sent := newDiagnosticSession(t)
	initializeTestSession(t, session)
	src := ubtest.ReadFixture(t, "testdata/ub/diagnostics/invalid/wrong-role.ub")

	rpcErr := openDocument(t, session, "file:///tmp/factory.ub", 1, src)
	require.Nil(t, rpcErr)
	require.Len(t, *sent, 1)
	params := requirePublishDiagnostics(t, (*sent)[0])
	require.Len(t, params.Diagnostics, 1)
	require.Contains(t, params.Diagnostics[0].Message, "schema:")
}

func TestSessionDidCloseClearsDiagnostics(t *testing.T) {
	session, sent := newDiagnosticSession(t)
	initializeTestSession(t, session)
	src := ubtest.ReadFixture(t, "testdata/ub/diagnostics/invalid/wrong-role.ub")
	uri := "file:///tmp/factory.ub"

	rpcErr := openDocument(t, session, uri, 1, src)
	require.Nil(t, rpcErr)
	rpcErr = closeDocument(t, session, uri)
	require.Nil(t, rpcErr)

	require.Len(t, *sent, 2)
	params := requirePublishDiagnostics(t, (*sent)[1])
	require.Equal(t, uri, params.URI)
	require.Nil(t, params.Version)
	require.Empty(t, params.Diagnostics)
}

func TestSessionDidChangeClearsDiagnostics(t *testing.T) {
	session, sent := newDiagnosticSession(t)
	initializeTestSession(t, session)
	invalid := ubtest.ReadFixture(t, "testdata/ub/diagnostics/invalid/wrong-role.ub")
	valid := ubtest.ReadValidFixture(t, "testdata/ub/diagnostics", "factory")

	rpcErr := openDocument(t, session, "file:///tmp/factory.ub", 1, invalid)
	require.Nil(t, rpcErr)
	rpcErr = changeDocument(t, session, "file:///tmp/factory.ub", 2, valid)
	require.Nil(t, rpcErr)
	require.Len(t, *sent, 2)
	params := requirePublishDiagnostics(t, (*sent)[1])
	require.Empty(t, params.Diagnostics)
}

func TestOpenProjectDefinesTheFactoryRoot(t *testing.T) {
	tests := []string{"blank", "new", "invalid", "Go module", "symlink"}
	var got strings.Builder
	for _, name := range tests {
		root, path, text, _ := goDefinitionProjectFixture(t,
			"testdata/ub/diagnostics/valid/library-api.ub")
		project := filepath.Join(root, deps.ProjectFileName)
		modified := ubtest.ReadFixture(t, project)
		blank := string(deps.EncodeProject(&deps.Project{}))
		switch name {
		case "blank":
			require.NoError(t, os.WriteFile(project, []byte(blank), 0o644))
		case "invalid":
			invalid := readDiagnosticFixture(t, "invalid/project-requirement-version")
			require.NoError(t, os.WriteFile(project, []byte(invalid), 0o644))
		case "new":
			require.NoError(t, os.Remove(project))
		case "Go module":
			require.NoError(t, os.Remove(project))
			writeGoMod(t, root, "example.com/root")
		case "symlink":
			target := filepath.Join(root, "project.txt")
			require.NoError(t, os.Rename(project, target))
			require.NoError(t, os.Symlink(target, project))
		}
		session, sent := newDiagnosticSession(t)
		initializeTestSession(t, session)
		uri := PathToFileURI(project)
		require.Nil(t, openDocument(t, session, uri, 1, blank))
		require.Nil(t, changeDocument(t, session, uri, 2, modified))
		*sent = nil
		require.Nil(t, openDocument(t, session, PathToFileURI(path), 1, text))
		require.Len(t, *sent, 1)
		params := requirePublishDiagnostics(t, (*sent)[0])
		require.Equal(t, PathToFileURI(path), params.URI)
		fmt.Fprintln(&got, name, diagnosticMessages(params.Diagnostics))
	}
	require.Equal(t, ubtest.ReadFixture(t, "testdata/open-project.txt"), got.String())
}

func TestFactoryDiagnosticsUseOpenDependencyFiles(t *testing.T) {
	root, path, _, cacheRoot := cachedGoDefinitionProject(t)
	source := readDiagnosticFixture(t, "valid/library-api")
	projectPath := filepath.Join(root, deps.ProjectFileName)
	lockPath := filepath.Join(root, deps.ProjectLockFileName)
	session, sent := newDiagnosticSession(t)
	initializeTestSession(t, session)
	session.projects = newProjectCacheWithRemote(root, func() (cachedRemoteSource, error) {
		return &resolve.RemoteResolver{CacheRoot: cacheRoot}, nil
	})
	uri := PathToFileURI(path)
	projectURI := PathToFileURI(projectPath)
	lockURI := PathToFileURI(lockPath)
	_, other, otherText, _ := goDefinitionProject(t)
	otherURI := PathToFileURI(other)
	require.Nil(t, openDocument(t, session, otherURI, 1, otherText))
	*sent = nil
	var got strings.Builder
	record := func(event string) {
		t.Helper()
		for _, notification := range *sent {
			params := requirePublishDiagnostics(t, notification)
			require.NotEqual(t, otherURI, params.URI)
			if params.URI == uri {
				require.NotNil(t, params.Version)
				fmt.Fprintln(&got, event, *params.Version, diagnosticMessages(params.Diagnostics))
			}
		}
		*sent = nil
	}
	require.Nil(t, openDocument(t, session, uri, 1, source))
	record("disk")
	dep := deps.Dependency{URL: "example.com/definition"}
	project := &deps.Project{}
	project.SetRequire(dep, "v1.1.0", false)
	require.Nil(t, openDocument(t, session, projectURI, 1, string(deps.EncodeProject(project))))
	record("raise minimum")

	lock, err := deps.ReadProjectLock(os.DirFS(root))
	require.NoError(t, err)
	lock.Deps[dep.String()].Version = "v1.1.0"
	data, err := deps.EncodeProjectLock(lock)
	require.NoError(t, err)
	require.Nil(t, openDocument(t, session, lockURI, 1, string(data)))
	record("update lock")
	lock.Deps[dep.String()].Version = "v1.0.1"
	data, err = deps.EncodeProjectLock(lock)
	require.NoError(t, err)
	require.Nil(t, changeDocument(t, session, lockURI, 2, string(data)))
	record("lower lock")
	require.Nil(t, closeDocument(t, session, lockURI))
	record("close lock")

	_, _, _, goDir := goDefinitionProject(t)
	project.Replace = map[deps.Dependency]string{dep: goDir}
	require.Nil(t, changeDocument(t, session, projectURI, 2, string(deps.EncodeProject(project))))
	record("replace")
	project.Replace = nil
	require.Nil(t, changeDocument(t, session, projectURI, 3, string(deps.EncodeProject(project))))
	record("remove replacement")
	require.Nil(t, closeDocument(t, session, projectURI))
	record("close project")
	require.Equal(t, ubtest.ReadFixture(t, "testdata/open-dependencies.txt"), got.String())
}

type sentNotification struct {
	method string
	params any
}

func newDiagnosticSession(t *testing.T) (*Session, *[]sentNotification) {
	t.Helper()
	session := NewSession("dev")
	sent := []sentNotification{}
	session.SetSender(func(method string, params any) error {
		sent = append(sent, sentNotification{method: method, params: params})
		return nil
	})
	return session, &sent
}

func openDocument(
	t *testing.T,
	session *Session,
	uri string,
	version int32,
	text string,
) *protocol.ResponseError {
	t.Helper()
	params := protocol.DidOpenTextDocumentParams{TextDocument: protocol.TextDocumentItem{
		URI: uri, LanguageID: "unobin", Version: version, Text: text,
	}}
	body, err := json.Marshal(params)
	require.NoError(t, err)
	_, rpcErr := session.HandleRequest(context.Background(), &protocol.RequestMessage{
		JSONRPC: "2.0", Method: "textDocument/didOpen", Params: body,
	})
	return rpcErr
}

func closeDocument(
	t *testing.T,
	session *Session,
	uri string,
) *protocol.ResponseError {
	t.Helper()
	params := protocol.DidCloseTextDocumentParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: uri},
	}
	body, err := json.Marshal(params)
	require.NoError(t, err)
	_, rpcErr := session.HandleRequest(context.Background(), &protocol.RequestMessage{
		JSONRPC: "2.0", Method: "textDocument/didClose", Params: body,
	})
	return rpcErr
}

func changeDocument(
	t *testing.T,
	session *Session,
	uri string,
	version int32,
	text string,
) *protocol.ResponseError {
	t.Helper()
	params := protocol.DidChangeTextDocumentParams{
		TextDocument:   protocol.VersionedTextDocumentIdentifier{URI: uri, Version: version},
		ContentChanges: []protocol.TextDocumentContentChangeEvent{{Text: text}},
	}
	body, err := json.Marshal(params)
	require.NoError(t, err)
	_, rpcErr := session.HandleRequest(context.Background(), &protocol.RequestMessage{
		JSONRPC: "2.0", Method: "textDocument/didChange", Params: body,
	})
	return rpcErr
}

func requirePublishDiagnostics(
	t *testing.T,
	notification sentNotification,
) protocol.PublishDiagnosticsParams {
	t.Helper()
	require.Equal(t, "textDocument/publishDiagnostics", notification.method)
	params, ok := notification.params.(protocol.PublishDiagnosticsParams)
	require.True(t, ok)
	return params
}

func readDiagnosticFixture(t testing.TB, name string) string {
	t.Helper()
	path := filepath.Join("testdata", "ub", "diagnostics", filepath.FromSlash(name)+".ub")
	return ubtest.ReadFixture(t, path)
}

func writeDiagnosticProject(
	t *testing.T,
	source string,
	project *deps.Project,
	lock *deps.ProjectLock,
) (string, string) {
	t.Helper()
	root := writeUBProject(t, project, lock)
	sourcePath := filepath.Join(root, "factory.ub")
	require.NoError(t, os.WriteFile(sourcePath, []byte(source), 0o644))
	return root, sourcePath
}

func diagnosticsForFixture(t *testing.T, name string, source string) []protocol.Diagnostic {
	t.Helper()
	switch name {
	case "invalid/go-field-typo":
		return diagnosticsForDefinitionFixture(t, source)
	case "invalid/missing-remote":
		return diagnosticsForMissingRemoteFixture(t, source)
	case "invalid/go-config-field-type":
		return diagnosticsForConfigFieldTypeFixture(t, source)
	case "valid/schema-config-split":
		return diagnosticsForConfigSchemaDependencyFixture(t, source)
	case "valid/library-api":
		return diagnosticsForDefinitionFixture(t, source)
	case "invalid/literal-constraint":
		return diagnosticsForLiteralConstraintFixture(t, source)
	case "invalid/nested-for-each":
		return diagnosticsForNestedForEachFixture(t, source)
	case "invalid/library-file-semantic-error":
		return diagnosticsForLibraryFixture(t, source)
	default:
		if strings.HasPrefix(name, "support/valid/") {
			return diagnosticsForSupportFixture(t, name, source)
		}
		return DiagnosticsForText(diagnosticFixturePath(name), source)
	}
}

func diagnosticsForDefinitionFixture(t *testing.T, source string) []protocol.Diagnostic {
	t.Helper()
	goDir, err := filepath.Abs(filepath.Join("..", "goschema", "testdata", "definition"))
	require.NoError(t, err)
	root, sourcePath := writeDiagnosticProject(t, source, &deps.Project{
		Requires: map[deps.Dependency]deps.Requirement{},
		Replace: map[deps.Dependency]string{
			{URL: "example.com/definition"}: goDir,
		},
	}, nil)
	return DiagnosticsForTextWithProjects(sourcePath, source, NewProjectCache(root))
}

func diagnosticsForMissingRemoteFixture(t *testing.T, source string) []protocol.Diagnostic {
	t.Helper()
	lock := deps.NewProjectLock()
	lock.ToolchainVersion = "dev"
	lock.Deps["example.com/missing"] = &deps.ProjectLockDep{
		Kind: deps.ProjectLockKindGo, Version: "v1.0.0", Commit: "missing",
	}
	root, sourcePath := writeDiagnosticProject(t, source, nil, lock)
	cache := newProjectCacheWithRemote(root, func() (cachedRemoteSource, error) {
		return &resolve.RemoteResolver{CacheRoot: t.TempDir()}, nil
	})
	return DiagnosticsForTextWithProjects(sourcePath, source, cache)
}

func diagnosticsForConfigFieldTypeFixture(t *testing.T, source string) []protocol.Diagnostic {
	t.Helper()
	libraryDir, err := filepath.Abs(filepath.Join("..", "goschema", "testdata", "extroot", "library"))
	require.NoError(t, err)
	sharedDir, err := filepath.Abs(filepath.Join("..", "goschema", "testdata", "extroot", "shared"))
	require.NoError(t, err)
	root, sourcePath := writeDiagnosticProject(t, source, &deps.Project{
		Requires: map[deps.Dependency]deps.Requirement{},
		Replace: map[deps.Dependency]string{
			{URL: "example.com/extlib"}: libraryDir,
		},
	}, nil)
	cache := newProjectCacheWithSchemaRoots(root, []goschema.ModuleRoot{
		{Path: "example.com/shared", Dir: sharedDir},
	})
	return DiagnosticsForTextWithProjects(sourcePath, source, cache)
}

func diagnosticsForConfigSchemaDependencyFixture(
	t *testing.T,
	source string,
) []protocol.Diagnostic {
	t.Helper()
	moduleDir, err := filepath.Abs(filepath.Join("..", "goschema", "testdata", "configforward"))
	require.NoError(t, err)
	root, sourcePath := writeDiagnosticProject(t, source, &deps.Project{
		Requires: map[deps.Dependency]deps.Requirement{},
		Replace: map[deps.Dependency]string{
			{URL: "example.com/aws"}: moduleDir,
		},
	}, nil)
	return DiagnosticsForTextWithProjects(sourcePath, source, NewProjectCache(root))
}

func diagnosticsForLiteralConstraintFixture(
	t *testing.T,
	source string,
) []protocol.Diagnostic {
	t.Helper()
	constraintsDir, err := filepath.Abs(
		filepath.Join("..", "goschema", "testdata", "constraints"))
	require.NoError(t, err)
	root := writeUBProject(t, &deps.Project{
		Requires: map[deps.Dependency]deps.Requirement{},
		Replace: map[deps.Dependency]string{
			{URL: "example.com/constraints"}: constraintsDir,
		},
	}, nil)
	sourcePath := filepath.Join(root, "factory.ub")
	require.NoError(t, os.WriteFile(sourcePath, []byte(source), 0o644))
	return DiagnosticsForTextWithProjects(sourcePath, source, NewProjectCache(root))
}

func diagnosticsForNestedForEachFixture(
	t testing.TB,
	source string,
) []protocol.Diagnostic {
	t.Helper()
	invalidDir := absDiagnosticFixturePath(t, "testdata/ub/diagnostics/invalid")
	path := filepath.Join(invalidDir, "factory.ub")
	workspace := absDiagnosticFixturePath(t, "testdata/ub/diagnostics")
	return DiagnosticsForTextWithProjects(path, source, NewProjectCache(workspace))
}

func diagnosticsForLibraryFixture(
	t testing.TB,
	source string,
) []protocol.Diagnostic {
	t.Helper()
	path := absDiagnosticFixturePath(t,
		"testdata/ub/diagnostics/invalid/library-file-semantic-error.ub")
	workspace := absDiagnosticFixturePath(t, "testdata/ub/diagnostics")
	return DiagnosticsForTextWithProjects(path, source, NewProjectCache(workspace))
}

func diagnosticsForSupportFixture(
	t testing.TB,
	name string,
	source string,
) []protocol.Diagnostic {
	t.Helper()
	path := absDiagnosticFixturePath(t,
		filepath.Join("testdata", "ub", "diagnostics", filepath.FromSlash(name)+".ub"))
	workspace := absDiagnosticFixturePath(t, "testdata/ub/diagnostics")
	return DiagnosticsForTextWithProjects(path, source, NewProjectCache(workspace))
}

func largeDiagnosticProject(b *testing.B, nodes int) (string, string, string) {
	b.Helper()
	definitionDir, err := filepath.Abs(
		filepath.Join("..", "goschema", "testdata", "definition"))
	require.NoError(b, err)
	root := b.TempDir()
	require.NoError(b, deps.WriteProject(filepath.Join(root, deps.ProjectFileName), &deps.Project{
		Requires: map[deps.Dependency]deps.Requirement{},
		Replace: map[deps.Dependency]string{
			{URL: "example.com/definition"}: definitionDir,
		},
	}))
	source := largeDiagnosticFactory(b, nodes)
	sourcePath := filepath.Join(root, "factory.ub")
	require.NoError(b, os.WriteFile(sourcePath, []byte(source), 0o644))
	return root, sourcePath, source
}

func largeDiagnosticFactory(b *testing.B, nodes int) string {
	b.Helper()
	template, err := os.ReadFile(filepath.Join("testdata", "large-diagnostic-factory.ub.tmpl"))
	require.NoError(b, err)
	var nodeText strings.Builder
	for i := range nodes {
		fmt.Fprintf(&nodeText, "    item-%03d: def.lookup { query: 'item-%03d' }\n", i, i)
	}
	return strings.ReplaceAll(string(template), "{{nodes}}", nodeText.String())
}

func absDiagnosticFixturePath(t testing.TB, path string) string {
	t.Helper()
	abs, err := filepath.Abs(path)
	require.NoError(t, err)
	return abs
}

func diagnosticFixturePath(name string) string {
	if strings.Contains(name, "project-") {
		return "project.ub"
	}
	return "factory.ub"
}

func diagnosticMessages(diags []protocol.Diagnostic) []string {
	messages := make([]string, 0, len(diags))
	for _, diag := range diags {
		messages = append(messages, diag.Message)
	}
	return messages
}

func TestDiagnosticsDoNotMapForeignFileParseOffset(t *testing.T) {
	err := parse.Errorf(parse.ErrParse, parse.Position{
		File: "lib/library.ub", Line: 3, Column: 2, Offset: 10,
	}, "unexpected token")

	got := diagnosticsForErrorWithPath("/ws/factory.ub", "line1\nline2\nline3\n", nil, err)
	require.Len(t, got, 1)
	require.Equal(t, protocol.Range{}, got[0].Range)
	require.Contains(t, got[0].Message, "lib/library.ub")
	require.Contains(t, got[0].Message, "unexpected token")
}
