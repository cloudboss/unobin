package lsp

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/cloudboss/unobin/internal/fuzzgen"
	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/lang/parse"
	"github.com/cloudboss/unobin/pkg/lsp/protocol"
)

func FuzzPositionsUTF16(f *testing.F) {
	f.Add("hello\nworld", 6, uint32(1), uint32(2))
	f.Add("a😀b\r\nc🚀d\re", 5, uint32(1), uint32(3))
	f.Add("a\x80\x80b", 2, uint32(0), uint32(2))
	f.Add("", 0, uint32(0), uint32(0))
	f.Add("café\n", 100, uint32(99), uint32(99))

	f.Fuzz(func(t *testing.T, text string, offset int, line, char uint32) {
		if len(text) > 8<<10 {
			return
		}
		doc := &Document{Text: text, Lines: buildLineInfo(text)}
		p1 := OffsetToLSP(text, offset)
		p2 := doc.OffsetToLSP(offset)
		if p1 != p2 {
			t.Fatalf("OffsetToLSP cached mismatch: %+v vs %+v", p1, p2)
		}

		reqPos := protocol.Position{Line: line, Character: char}
		o1, ok1 := LSPToOffset(text, reqPos)
		o2, ok2 := doc.LSPToOffset(reqPos)
		if o1 != o2 || ok1 != ok2 {
			t.Fatalf("LSPToOffset cached mismatch: (%d,%v) vs (%d,%v)", o1, ok1, o2, ok2)
		}
		if ok1 && (o1 < 0 || o1 > len(text)) {
			t.Fatalf("LSPToOffset returned out-of-bounds offset %d for len %d", o1, len(text))
		}

		backOff, ok := LSPToOffset(text, p1)
		if !ok || backOff < 0 || backOff > len(text) {
			t.Fatalf("LSPToOffset rejected OffsetToLSP result %+v: (%d,%v)", p1, backOff, ok)
		}

		if utf8.ValidString(text) {
			prev := protocol.Position{}
			for i := range text {
				pos := OffsetToLSP(text, i)
				if i > 0 && comparePosition(pos, prev) < 0 {
					t.Fatalf("OffsetToLSP not monotonic at %d: %+v < %+v", i, pos, prev)
				}
				prev = pos
				if i > 0 && text[i] == '\n' && text[i-1] == '\r' {
					continue
				}
				got, ok := LSPToOffset(text, pos)
				if !ok || got != i {
					t.Fatalf("UTF-16 inverse failed at offset %d (pos=%+v): got (%d,%v)",
						i, pos, got, ok)
				}
			}
			for _, li := range doc.Lines {
				slice := text[li.Start:li.End]
				wantLen := len(utf16.Encode([]rune(slice)))
				if gotLen := utf16Len(slice); gotLen != wantLen {
					t.Fatalf("utf16Len(%q) = %d, want %d", slice, gotLen, wantLen)
				}
			}
		}
	})
}

func FuzzLSPFeatures(f *testing.F) {
	seeds, err := ubtest.CollectFuzzSeeds(
		4<<10,
		"testdata/ub/symbols",
		"testdata/ub/diagnostics",
		"testdata/ub/completion",
		"testdata/ub/formatting",
	)
	if err != nil {
		f.Fatalf("collect lsp seeds: %v", err)
	}
	for _, src := range seeds {
		f.Add(string(src), uint32(0), uint32(0))
	}
	f.Add("factory: {\n  inputs: { name: { type: string } }\n}\n", uint32(1), uint32(14))

	root := f.TempDir()
	path := filepath.Join(root, "factory.ub")

	f.Fuzz(func(t *testing.T, text string, line, char uint32) {
		if len(text) > 4<<10 {
			return
		}
		projects := newProjectCacheWithRemoteAndSchemaRoots(
			root,
			func() (cachedRemoteSource, error) { return nil, nil },
			nil,
		)
		pos := protocol.Position{Line: line, Character: char}

		diags := DiagnosticsForTextWithProjects(path, text, projects)
		for _, d := range diags {
			assertValidLSPRange(t, text, d.Range)
		}

		syms, rpcErr := DocumentSymbolsForText(path, text)
		if rpcErr == nil {
			assertValidSymbols(t, text, syms)
		}

		comp, rpcErr := CompleteForText(path, text, pos, projects)
		if rpcErr == nil {
			if comp.Items == nil {
				t.Fatalf("CompleteForText returned nil Items slice")
			}
			for _, item := range comp.Items {
				if item.TextEdit != nil {
					assertValidLSPRange(t, text, item.TextEdit.Range)
				}
			}
		}

		hover, rpcErr := HoverForText(path, text, pos, projects)
		if rpcErr == nil && hover != nil && hover.Range != nil {
			assertValidLSPRange(t, text, *hover.Range)
		}

		locs, rpcErr := DefinitionForText(path, text, pos, projects)
		if rpcErr == nil {
			uri := PathToFileURI(path)
			for _, loc := range locs {
				if loc.URI == uri {
					assertValidLSPRange(t, text, loc.Range)
				}
			}
		}

		edits, rpcErr := FormatText(path, text)
		if rpcErr == nil && len(edits) > 0 {
			for _, ed := range edits {
				assertValidLSPRange(t, text, ed.Range)
			}
			applied := applyLSPTextEdits(t, text, edits)
			if _, err := lang.ParseSource(path, []byte(applied)); err != nil {
				t.Fatalf("FormatText emitted unparseable UB: %v\n%s", err, applied)
			}
			edits2, rpcErr2 := FormatText(path, applied)
			if rpcErr2 != nil {
				t.Fatalf("second FormatText failed: %v", rpcErr2)
			}
			if len(edits2) != 0 {
				t.Fatalf("FormatText not idempotent: got %d edits on second pass", len(edits2))
			}
		}
	})
}

func FuzzInterpolationAndCommentScanners(f *testing.F) {
	f.Add("a: $'hello {{ x.y }} world' # comment\n", 15)
	f.Add("a: $'''|\n  pre {{ a + b }} post\n  '''\n", 18)
	f.Add("a: 'plain {{ not_interp }}' # tail\n", 14)
	f.Add("a: $'''{{ '}}' }}'''\n", 10)

	f.Fuzz(func(t *testing.T, text string, offset int) {
		if len(text) > 4<<10 {
			return
		}
		_ = offsetInCommentOrString(text, offset)
		_ = tokenAtOffset(text, offset)
		if offset >= 0 && offset <= len(text) {
			_ = singleQuotedLiteralEnd(text, offset)
			_ = symbolEnd(text, offset)
		}

		parsed, err := parse.ParseSource("fuzz.ub", []byte(text))
		if err != nil {
			return
		}
		for _, cm := range parsed.Comments {
			start := cm.S.Start.Offset + 1
			end := cm.S.End.Offset
			if end > start && end <= len(text) {
				mid := start + (end-start)/2
				if !offsetInCommentOrString(text, mid) {
					t.Fatalf("offset %d inside comment not detected in %q", mid, text)
				}
			}
		}
	})
}

func FuzzLSPSessionStateMachine(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11})
	f.Add([]byte{1, 0, 2, 0, 3, 0, 4, 0, 5, 0})

	snippets := []string{
		"factory: {\n  inputs: { name: { type: string } }\n  outputs: { out: input.name }\n}\n",
		"factory: {\n  inputs: { count: { type: integer } }\n  outputs: { bad: input.missing }\n}\n",
		"factory: { broken\n",
		"project: { requires: {} }\n",
	}

	f.Fuzz(func(t *testing.T, raw []byte) {
		cur := fuzzgen.New(raw)
		root := t.TempDir()
		uris := []string{
			PathToFileURI(filepath.Join(root, "factory.ub")),
			PathToFileURI(filepath.Join(root, "other.ub")),
		}

		session := NewSession("dev")
		session.projects = newProjectCacheWithRemoteAndSchemaRoots(
			root,
			func() (cachedRemoteSource, error) { return nil, nil },
			nil,
		)
		published := map[string][]protocol.Diagnostic{}
		session.SetSender(func(method string, params any) error {
			if method == "textDocument/publishDiagnostics" {
				if p, ok := params.(protocol.PublishDiagnosticsParams); ok {
					published[p.URI] = p.Diagnostics
				}
			}
			return nil
		})

		ctx := context.Background()
		initParams, _ := json.Marshal(protocol.InitializeParams{
			RootURI: PathToFileURI(root),
		})
		_, rpcErr := session.HandleRequest(ctx, &protocol.RequestMessage{
			JSONRPC: "2.0",
			ID:      intID(1),
			Method:  "initialize",
			Params:  initParams,
		})
		if rpcErr != nil {
			t.Fatalf("initialize failed: %v", rpcErr)
		}
		_, _ = session.HandleRequest(ctx, &protocol.RequestMessage{
			JSONRPC: "2.0",
			Method:  "initialized",
		})

		openDocs := map[string]string{}
		version := int32(1)
		reqID := 2
		for range cur.Count(8) {
			uri := fuzzgen.Pick(cur, uris)
			op := cur.Intn(6)
			switch op {
			case 0: // didOpen
				text := fuzzgen.Pick(cur, snippets)
				params, _ := json.Marshal(protocol.DidOpenTextDocumentParams{
					TextDocument: protocol.TextDocumentItem{
						URI: uri, LanguageID: "unobin", Version: version, Text: text,
					},
				})
				version++
				_, _ = session.HandleRequest(ctx, &protocol.RequestMessage{
					JSONRPC: "2.0", Method: "textDocument/didOpen", Params: params,
				})
				openDocs[uri] = text
			case 1: // didChange
				if _, isOpen := openDocs[uri]; !isOpen {
					continue
				}
				text := fuzzgen.Pick(cur, snippets)
				params, _ := json.Marshal(protocol.DidChangeTextDocumentParams{
					TextDocument: protocol.VersionedTextDocumentIdentifier{
						URI: uri, Version: version,
					},
					ContentChanges: []protocol.TextDocumentContentChangeEvent{{Text: text}},
				})
				version++
				_, _ = session.HandleRequest(ctx, &protocol.RequestMessage{
					JSONRPC: "2.0", Method: "textDocument/didChange", Params: params,
				})
				openDocs[uri] = text
			case 2: // didClose
				params, _ := json.Marshal(protocol.DidCloseTextDocumentParams{
					TextDocument: protocol.TextDocumentIdentifier{URI: uri},
				})
				_, _ = session.HandleRequest(ctx, &protocol.RequestMessage{
					JSONRPC: "2.0", Method: "textDocument/didClose", Params: params,
				})
				delete(openDocs, uri)
				if len(published[uri]) != 0 {
					t.Fatalf("didClose left %d diagnostics for %s", len(published[uri]), uri)
				}
			case 3: // documentSymbol
				params, _ := json.Marshal(protocol.DocumentSymbolParams{
					TextDocument: protocol.TextDocumentIdentifier{URI: uri},
				})
				_, _ = session.HandleRequest(ctx, &protocol.RequestMessage{
					JSONRPC: "2.0", ID: intID(reqID),
					Method: "textDocument/documentSymbol", Params: params,
				})
				reqID++
			case 4: // completion
				params, _ := json.Marshal(protocol.CompletionParams{
					TextDocument: protocol.TextDocumentIdentifier{URI: uri},
					Position:     protocol.Position{Line: uint32(cur.Intn(4)), Character: uint32(cur.Intn(20))},
				})
				_, _ = session.HandleRequest(ctx, &protocol.RequestMessage{
					JSONRPC: "2.0", ID: intID(reqID),
					Method: "textDocument/completion", Params: params,
				})
				reqID++
			default: // hover
				params, _ := json.Marshal(protocol.HoverParams{
					TextDocument: protocol.TextDocumentIdentifier{URI: uri},
					Position:     protocol.Position{Line: uint32(cur.Intn(4)), Character: uint32(cur.Intn(20))},
				})
				_, _ = session.HandleRequest(ctx, &protocol.RequestMessage{
					JSONRPC: "2.0", ID: intID(reqID),
					Method: "textDocument/hover", Params: params,
				})
				reqID++
			}
		}

		// Warm stateful session diagnostics must match a fresh cold check.
		coldProjects := newProjectCacheWithRemoteAndSchemaRoots(
			root,
			func() (cachedRemoteSource, error) { return nil, nil },
			nil,
		)
		for uri, text := range openDocs {
			path, err := FileURIToPath(uri)
			if err != nil {
				continue
			}
			cold := DiagnosticsForTextWithProjects(path, text, coldProjects)
			warm := published[uri]
			if len(warm) != len(cold) {
				t.Fatalf("warm vs cold diagnostic count mismatch for %s: warm=%d cold=%d",
					uri, len(warm), len(cold))
			}
		}
	})
}

func intID(n int) *protocol.ID {
	raw, _ := json.Marshal(n)
	var id protocol.ID
	_ = json.Unmarshal(raw, &id)
	return &id
}

func comparePosition(a, b protocol.Position) int {
	if a.Line != b.Line {
		if a.Line < b.Line {
			return -1
		}
		return 1
	}
	if a.Character < b.Character {
		return -1
	}
	if a.Character > b.Character {
		return 1
	}
	return 0
}

func assertValidLSPRange(t *testing.T, text string, r protocol.Range) {
	t.Helper()
	if comparePosition(r.Start, r.End) > 0 {
		t.Fatalf("inverted LSP range: %+v", r)
	}
	startOff, okStart := LSPToOffset(text, r.Start)
	endOff, okEnd := LSPToOffset(text, r.End)
	if !okStart || !okEnd || startOff > endOff {
		t.Fatalf("invalid LSP range %+v for text len %d: start=(%d,%v) end=(%d,%v)",
			r, len(text), startOff, okStart, endOff, okEnd)
	}
}

func assertValidSymbols(t *testing.T, text string, syms []protocol.DocumentSymbol) {
	t.Helper()
	for _, sym := range syms {
		if sym.Name == "" {
			t.Fatalf("DocumentSymbol has empty name: %+v", sym)
		}
		assertValidLSPRange(t, text, sym.Range)
		assertValidLSPRange(t, text, sym.SelectionRange)
		if comparePosition(sym.Range.Start, sym.SelectionRange.Start) > 0 ||
			comparePosition(sym.SelectionRange.End, sym.Range.End) > 0 {
			t.Fatalf("symbol %q SelectionRange %+v not within Range %+v",
				sym.Name, sym.SelectionRange, sym.Range)
		}
		assertValidSymbols(t, text, sym.Children)
	}
}

func applyLSPTextEdits(t *testing.T, text string, edits []protocol.TextEdit) string {
	t.Helper()
	if len(edits) != 1 {
		t.Fatalf("expected single full-document edit, got %d", len(edits))
	}
	startOff, okStart := LSPToOffset(text, edits[0].Range.Start)
	endOff, okEnd := LSPToOffset(text, edits[0].Range.End)
	if !okStart || !okEnd {
		t.Fatalf("edit range %+v invalid", edits[0].Range)
	}
	return text[:startOff] + edits[0].NewText + text[endOff:]
}
