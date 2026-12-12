package lsp

import (
	"strings"

	"github.com/cloudboss/unobin/pkg/lang/parse"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
	"github.com/cloudboss/unobin/pkg/lsp/protocol"
)

// DocumentSymbolsForText parses UB text and returns document symbols.
func DocumentSymbolsForText(
	path string,
	text string,
) ([]protocol.DocumentSymbol, *protocol.ResponseError) {
	file, err := syntax.ParseSource(path, []byte(text))
	if err != nil {
		return []protocol.DocumentSymbol{}, nil
	}
	return documentSymbols(file, text, nil), nil
}

func documentSymbols(
	file *syntax.File,
	text string,
	lines []LineInfo,
) []protocol.DocumentSymbol {
	if file == nil {
		return nil
	}
	if len(lines) == 0 {
		lines = buildLineInfo(text)
	}
	switch file.Kind {
	case syntax.FileFactory:
		if file.Factory == nil {
			return nil
		}
		return factorySymbols(text, lines, file.Factory.Body)
	case syntax.FileStack:
		return stackSymbols(text, lines, file.Stack)
	case syntax.FileProject:
		return projectSymbols(text, lines, file.Project)
	case syntax.FileProjectLock:
		return projectLockSymbols(text, lines, file.ProjectLock)
	case syntax.FileLibrary:
		return librarySymbols(text, lines, file.Library)
	default:
		return nil
	}
}

func factorySymbols(
	text string,
	lines []LineInfo,
	body syntax.FactoryBody,
) []protocol.DocumentSymbol {
	symbols := make([]protocol.DocumentSymbol, 0,
		len(body.Assets)+len(body.Inputs)+len(body.Locals)+len(body.Constraints)+
			len(body.Imports)+
			len(body.LibraryConfigs)+len(body.StateMoves)+len(body.Resources)+
			len(body.Data)+len(body.Actions)+len(body.Outputs))
	for _, item := range body.Assets {
		symbols = append(symbols, symbolFromSpan(text, lines, "asset."+item.Name.Name,
			protocol.SymbolKindVariable, item.Name.S))
	}
	for _, input := range body.Inputs {
		symbols = append(symbols, symbolFromSpan(text, lines, "input."+input.Name.Name,
			protocol.SymbolKindVariable, input.Name.S))
	}
	for _, local := range body.Locals {
		symbols = append(symbols, symbolFromSpan(text, lines, "local."+local.Name.Name,
			protocol.SymbolKindVariable, local.Name.S))
	}
	for _, constraint := range body.Constraints {
		symbols = append(symbols, symbolFromSpan(text, lines, "constraint",
			protocol.SymbolKindFunction, constraint.S))
	}
	for _, imp := range body.Imports {
		symbols = append(symbols, symbolFromSpan(text, lines, "import."+imp.Alias.Name,
			protocol.SymbolKindModule, imp.Alias.S))
	}
	for _, config := range body.LibraryConfigs {
		symbols = append(symbols, symbolFromSpan(text, lines, "library-config."+config.Alias.Name,
			protocol.SymbolKindField, config.Alias.S))
	}
	for _, move := range body.StateMoves {
		symbols = append(symbols, symbolFromSpan(text, lines, stateMoveSymbolName(move),
			protocol.SymbolKindField, stateMoveSymbolSpan(move)))
	}
	for _, node := range body.Resources {
		symbols = append(symbols, nodeSymbol(text, lines, node))
	}
	for _, node := range body.Data {
		symbols = append(symbols, nodeSymbol(text, lines, node))
	}
	for _, node := range body.Actions {
		symbols = append(symbols, nodeSymbol(text, lines, node))
	}
	for _, output := range body.Outputs {
		symbols = append(symbols, symbolFromSpan(text, lines, "output."+output.Name.Name,
			protocol.SymbolKindVariable, output.Name.S))
	}
	return symbols
}

func stackSymbols(
	text string,
	lines []LineInfo,
	stack *syntax.StackFile,
) []protocol.DocumentSymbol {
	if stack == nil {
		return nil
	}
	var symbols []protocol.DocumentSymbol
	if stack.Factory != nil && stack.Factory.Inputs != nil {
		for _, field := range stack.Factory.Inputs.Fields {
			name := "factory.input." + fieldKeyDisplay(field.Key)
			symbols = append(symbols, symbolFromSpan(text, lines, name,
				protocol.SymbolKindVariable, field.Key.S))
		}
	}
	if stack.State != nil {
		symbols = append(symbols, symbolFromSpan(text, lines, "state."+stack.State.Selector.Name,
			protocol.SymbolKindField, stack.State.Selector.S))
	}
	if stack.Encryption != nil {
		name := "encryption." + stack.Encryption.Selector.Name
		symbols = append(symbols, symbolFromSpan(text, lines, name,
			protocol.SymbolKindField, stack.Encryption.Selector.S))
	}
	for _, local := range stack.Locals {
		symbols = append(symbols, symbolFromSpan(text, lines, "local."+local.Name.Name,
			protocol.SymbolKindVariable, local.Name.S))
	}
	if stack.Parallelism != nil {
		symbols = append(symbols, symbolFromSpan(text, lines, "parallelism",
			protocol.SymbolKindField, stack.Parallelism.Span()))
	}
	return symbols
}

func projectSymbols(
	text string,
	lines []LineInfo,
	project *syntax.ProjectFile,
) []protocol.DocumentSymbol {
	if project == nil {
		return nil
	}
	var symbols []protocol.DocumentSymbol
	if project.UnobinVersion != nil {
		symbols = append(symbols, symbolFromSpan(text, lines, "unobin-version",
			protocol.SymbolKindField, project.UnobinVersion.Span()))
	}
	for _, require := range project.Requires {
		symbols = append(symbols, symbolFromSpan(text, lines, "requires."+require.ID.Value,
			protocol.SymbolKindModule, require.ID.S))
	}
	for _, replace := range project.Replace {
		symbols = append(symbols, symbolFromSpan(text, lines, "replace."+replace.ID.Value,
			protocol.SymbolKindModule, replace.ID.S))
	}
	return symbols
}

func projectLockSymbols(
	text string,
	lines []LineInfo,
	projectLock *syntax.ProjectLockFile,
) []protocol.DocumentSymbol {
	if projectLock == nil {
		return nil
	}
	var symbols []protocol.DocumentSymbol
	if projectLock.Version != nil {
		symbols = append(symbols, symbolFromSpan(text, lines, "version",
			protocol.SymbolKindField, projectLock.Version.Span()))
	}
	if projectLock.Toolchain != nil &&
		projectLock.Toolchain.UnobinVersion != nil {
		symbols = append(symbols, symbolFromSpan(text, lines, "toolchain.unobin-version",
			protocol.SymbolKindField, projectLock.Toolchain.UnobinVersion.Span()))
	}
	for _, dep := range projectLock.Deps {
		symbols = append(symbols, symbolFromSpan(text, lines, "deps."+dep.ID.Value,
			protocol.SymbolKindModule, dep.ID.S))
	}
	return symbols
}

func librarySymbols(
	text string,
	lines []LineInfo,
	library *syntax.LibraryFile,
) []protocol.DocumentSymbol {
	if library == nil {
		return nil
	}
	symbols := make([]protocol.DocumentSymbol, 0, len(library.Exports))
	for _, export := range library.Exports {
		name := string(export.Kind) + "." + export.Name.Name
		symbol := symbolFromSpan(text, lines, name, protocol.SymbolKindClass, export.Name.S)
		symbol.Range = rangeFromSpanWithLines(text, lines, export.S)
		symbol.Children = factorySymbols(text, lines, export.Body)
		symbols = append(symbols, symbol)
	}
	return symbols
}

func nodeSymbol(text string, lines []LineInfo, node syntax.NodeDecl) protocol.DocumentSymbol {
	name := string(node.Kind) + "." + node.Name.Name
	return symbolFromSpan(text, lines, name, protocol.SymbolKindClass, node.Name.S)
}

func stateMoveSymbolName(move syntax.StateMoveDecl) string {
	if move.From == nil || move.To == nil {
		return "state-move"
	}
	return "state-move." + move.From.Ref.String() + " -> " + move.To.Ref.String()
}

func stateMoveSymbolSpan(move syntax.StateMoveDecl) parse.Span {
	if move.From != nil {
		return move.From.S
	}
	return move.S
}

func fieldKeyDisplay(key parse.FieldKey) string {
	switch key.Kind {
	case parse.FieldString:
		return key.String
	case parse.FieldPath:
		return strings.Join(key.Path, ".")
	default:
		return key.Name
	}
}

func symbolFromSpan(
	text string,
	lines []LineInfo,
	name string,
	kind protocol.SymbolKind,
	span parse.Span,
) protocol.DocumentSymbol {
	rangeText := rangeFromSpanWithLines(text, lines, span)
	return protocol.DocumentSymbol{
		Name:           name,
		Kind:           kind,
		Range:          rangeText,
		SelectionRange: rangeText,
	}
}

func rangeFromSpan(text string, span parse.Span) protocol.Range {
	return rangeFromSpanWithLines(text, buildLineInfo(text), span)
}

func rangeFromSpanWithLines(text string, lines []LineInfo, span parse.Span) protocol.Range {
	start := span.Start.Offset
	end := start
	if !span.End.IsZero() {
		end = span.End.Offset
	}
	if end <= start {
		end = symbolEnd(text, start)
	}
	if end < start {
		end = start
	}
	return protocol.Range{
		Start: offsetToLSPWithLines(text, lines, start),
		End:   offsetToLSPWithLines(text, lines, end),
	}
}

func symbolEnd(text string, start int) int {
	if start < 0 || start >= len(text) {
		return start
	}
	if text[start] == '\'' {
		for i := start + 1; i < len(text); i++ {
			if text[i] == '\\' {
				i++
				continue
			}
			if text[i] == '\'' {
				return i + 1
			}
		}
		return start
	}
	end := start
	for end < len(text) && isSymbolByte(text[end]) {
		end++
	}
	return end
}

func isSymbolByte(b byte) bool {
	return b == '@' || b == '-' || b == '.' || b == '_' ||
		(b >= '0' && b <= '9') ||
		(b >= 'A' && b <= 'Z') ||
		(b >= 'a' && b <= 'z')
}
