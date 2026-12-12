package lsp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/lsp/protocol"
)

func TestHoverInputTypeAndDescription(t *testing.T) {
	root, path, source := completionProject(t)

	hover, rpcErr := HoverForText(path, source,
		positionInText(source, "input.region", "region"), NewProjectCache(root))
	require.Nil(t, rpcErr)
	require.NotNil(t, hover)
	require.Contains(t, hover.Contents.Value, "input region: string")
	require.Contains(t, hover.Contents.Value, "AWS region to use.")
}

func TestHoverLocalInferredType(t *testing.T) {
	root, path, source := completionProject(t)

	hover, rpcErr := HoverForText(path, source,
		positionInText(source, "local.name", "name"), NewProjectCache(root))
	require.Nil(t, rpcErr)
	require.NotNil(t, hover)
	require.Equal(t, "local name: string", hover.Contents.Value)
}

func TestHoverFileAssetMetadata(t *testing.T) {
	root, path, source := assetEditorProject(t, "factory")

	hover, rpcErr := HoverForText(path, source,
		positionInText(source, "asset.file", "file"), NewProjectCache(root))
	require.Nil(t, rpcErr)
	require.NotNil(t, hover)
	require.Contains(t, hover.Contents.Value, "kind: file")
	require.Contains(t, hover.Contents.Value, "mode: 0644")
	require.Regexp(t, `content-sha256: [0-9a-f]{64}`, hover.Contents.Value)
	require.NotContains(t, hover.Contents.Value, root)
}

func TestHoverDirectoryAssetEntryMetadata(t *testing.T) {
	root, path, source := assetEditorProject(t, "factory")

	hover, rpcErr := HoverForText(path, source,
		positionInText(source, "'nested'", "nested"), NewProjectCache(root))
	require.Nil(t, rpcErr)
	require.NotNil(t, hover)
	require.True(t, strings.HasPrefix(hover.Contents.Value, "asset.tree['nested']\n"))
	require.Contains(t, hover.Contents.Value, "kind: directory")
	require.Contains(t, hover.Contents.Value, "mode: 0755")
	require.Regexp(t, `content-sha256: [0-9a-f]{64}`, hover.Contents.Value)
	require.NotContains(t, hover.Contents.Value, root)
}

func TestHoverAssetMetadataCacheInvalidation(t *testing.T) {
	root, path, source := assetEditorProject(t, "factory")
	cache := NewProjectCache(root)
	pos := positionInText(source, "asset.file", "file")

	before, rpcErr := HoverForText(path, source, pos, cache)
	require.Nil(t, rpcErr)
	require.NotNil(t, before)

	assetPath := filepath.Join(root, "data", "file.txt")
	require.NoError(t, os.WriteFile(assetPath, []byte("changed asset\n"), 0o644))
	cache.InvalidatePath(assetPath)

	after, rpcErr := HoverForText(path, source, pos, cache)
	require.Nil(t, rpcErr)
	require.NotNil(t, after)
	require.NotEqual(t, before.Contents.Value, after.Contents.Value)
}

func TestAssetHoverReadsTheFileAgainAfterClose(t *testing.T) {
	root, path, source := assetEditorProject(t, "factory")
	session, _ := newDiagnosticSession(t)
	initializeTestSession(t, session)
	uri := PathToFileURI(path)
	pos := positionInText(source, "asset.file", "file")
	_, other, otherSource := assetEditorProject(t, "factory")
	otherURI := PathToFileURI(other)
	require.Nil(t, openDocument(t, session, otherURI, 1, otherSource))
	otherHover, rpcErr := requestHover(t, session, otherURI, pos)
	require.Nil(t, rpcErr)
	require.NotNil(t, otherHover)
	require.Len(t, session.projects.assetSets, 1)
	var got strings.Builder
	hover := func() {
		t.Helper()
		result, rpcErr := requestHover(t, session, uri, pos)
		require.Nil(t, rpcErr)
		require.NotNil(t, result)
		got.WriteString(result.(*protocol.Hover).Contents.Value)
		got.WriteByte('\n')
	}
	require.Nil(t, openDocument(t, session, uri, 1, source))
	hover()
	require.Len(t, session.projects.assetSets, 2)
	require.Nil(t, closeDocument(t, session, uri))
	require.Len(t, session.projects.assetSets, 1)
	updated := ubtest.ReadFixture(t, filepath.Join(root, "data", "tree", "nested", "file.txt"))
	require.NoError(t, os.WriteFile(filepath.Join(root, "data", "file.txt"), []byte(updated), 0o644))
	require.Nil(t, openDocument(t, session, uri, 1, source))
	hover()
	require.Equal(t, ubtest.ReadFixture(t, "testdata/reopened-asset.txt"), got.String())
}

func TestHoverAssetCacheSurvivesUnrelatedEdits(t *testing.T) {
	root, path, source := assetEditorProject(t, "factory")
	cache := NewProjectCache(root)
	pos := positionInText(source, "asset.file", "file")

	before, rpcErr := HoverForText(path, source, pos, cache)
	require.Nil(t, rpcErr)
	require.NotNil(t, before)
	require.Len(t, cache.assetSets, 1)

	edited := "\n\n" + source
	after, rpcErr := HoverForText(path, edited, positionInText(edited, "asset.file", "file"), cache)
	require.Nil(t, rpcErr)
	require.NotNil(t, after)
	require.Equal(t, before.Contents.Value, after.Contents.Value)
	require.Len(t, cache.assetSets, 1)
}

func TestHoverGoSchemaFieldType(t *testing.T) {
	root, path, source, _ := goDefinitionProject(t)

	hover, rpcErr := HoverForText(path, source,
		positionInText(source, "server-name: 'web'", "server-name"), NewProjectCache(root))
	require.Nil(t, rpcErr)
	require.NotNil(t, hover)
	require.Equal(t, "server-name: string", hover.Contents.Value)
}

func TestHoverUnknownGoNodeSelectorReturnsNoHover(t *testing.T) {
	root, path, source, _ := goDefinitionProjectFixture(
		t, "testdata/ub/definition/valid/go-backed-unknown-node.ub",
	)

	hover, rpcErr := HoverForText(path, source,
		positionInText(source, "server-name: 'web'", "server-name"), NewProjectCache(root))
	require.Nil(t, rpcErr)
	require.Nil(t, hover)
}

func TestHoverNestedGoOutputFieldType(t *testing.T) {
	root, path, source, _ := goDefinitionProjectFixture(
		t, "testdata/ub/definition/valid/go-backed-nested-output.ub",
	)

	hover, rpcErr := HoverForText(path, source,
		positionInText(source, "resource.server.endpoint.url", "url"), NewProjectCache(root))
	require.Nil(t, rpcErr)
	require.NotNil(t, hover)
	require.Equal(t, "url: string", hover.Contents.Value)
}

func TestHoverGoFunctionSignature(t *testing.T) {
	root, path, source, _ := goDefinitionProject(t)

	hover, rpcErr := HoverForText(path, source,
		positionInText(source, "def.slug('v1')", "slug"), NewProjectCache(root))
	require.Nil(t, rpcErr)
	require.NotNil(t, hover)
	require.Equal(t, "slug(string) string", hover.Contents.Value)
}

func TestHoverFunctionWithMissingCachedSourceReturnsNoHover(t *testing.T) {
	_, path, source, cache := missingCachedGoDefinitionProject(t)

	hover, rpcErr := HoverForText(path, source,
		positionInText(source, "def.slug('v1')", "slug"), cache)
	require.Nil(t, rpcErr)
	require.Nil(t, hover)
}

func TestHoverUnknownTarget(t *testing.T) {
	root, path, source := completionProject(t)

	hover, rpcErr := HoverForText(path, source,
		positionInText(source, "value: null", "null"), NewProjectCache(root))
	require.Nil(t, rpcErr)
	require.Nil(t, hover)
}

func TestHoverInvalidSourceReturnsNoHover(t *testing.T) {
	root, path, source := inputDeclarationCompletionProject(t)
	source, pos := inputDeclarationSourceWithPrefix(t, source, "h")

	hover, rpcErr := HoverForText(path, source, pos, NewProjectCache(root))
	require.Nil(t, rpcErr)
	require.Nil(t, hover)
}

func TestSessionHoverReturnsContents(t *testing.T) {
	_, path, source := completionProject(t)
	session := NewSession("dev")
	initializeTestSession(t, session)
	uri := PathToFileURI(path)
	rpcErr := openDocument(t, session, uri, 1, source)
	require.Nil(t, rpcErr)

	result, rpcErr := requestHover(t, session, uri,
		positionInText(source, "input.region", "region"))
	require.Nil(t, rpcErr)
	hover, ok := result.(*protocol.Hover)
	require.True(t, ok)
	require.Contains(t, hover.Contents.Value, "input region: string")
}

func TestSessionHoverInvalidSourceReturnsNoHover(t *testing.T) {
	_, path, source := inputDeclarationCompletionProject(t)
	source, pos := inputDeclarationSourceWithPrefix(t, source, "h")
	session := NewSession("dev")
	initializeTestSession(t, session)
	uri := PathToFileURI(path)
	rpcErr := openDocument(t, session, uri, 1, source)
	require.Nil(t, rpcErr)

	result, rpcErr := requestHover(t, session, uri, pos)
	require.Nil(t, rpcErr)
	require.Nil(t, result)
}

func requestHover(
	t *testing.T,
	session *Session,
	uri string,
	pos protocol.Position,
) (any, *protocol.ResponseError) {
	t.Helper()
	params := protocol.HoverParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: uri},
		Position:     pos,
	}
	body, err := json.Marshal(params)
	require.NoError(t, err)
	return session.HandleRequest(context.Background(), &protocol.RequestMessage{
		JSONRPC: "2.0", Method: "textDocument/hover", Params: body,
	})
}
