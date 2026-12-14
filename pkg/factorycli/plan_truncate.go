package factorycli

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/cloudboss/unobin/pkg/asset"
	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/runtime"
)

const (
	defaultPlanMaxValueLen = 200
	stringBreakChars       = "/?&#:;.,|@=_-+"
	literalBreakChars      = stringBreakChars + "{}[]"
)

type planRenderOptions struct {
	ascii       bool
	full        bool
	maxValueLen int
}

func (o planRenderOptions) effectiveMaxValueLen() int {
	if o.full {
		return 0
	}
	if o.maxValueLen > 0 {
		return o.maxValueLen
	}
	return defaultPlanMaxValueLen
}

type truncateToken struct {
	start       int
	end         int
	cols        int
	isSpace     bool
	breakBefore bool
	breakAfter  bool
}

func formatPlanValue(v any, maxLen int) (string, bool) {
	if maxLen <= 0 {
		return formatValue(v), false
	}
	switch x := v.(type) {
	case runtime.PendingValue, asset.PathRef, asset.ContentRef, nil:
		return formatValue(v), false
	case string:
		display := asset.DisplayReference(x)
		if display != x {
			return display, false
		}
		return truncateQuotedString(lang.Render(x), maxLen)
	default:
		return truncateRenderedLiteral(formatValue(v), maxLen)
	}
}

func truncateQuotedString(rendered string, maxLen int) (string, bool) {
	if utf8.RuneCountInString(rendered) <= maxLen {
		return rendered, false
	}
	if len(rendered) < 2 || rendered[0] != '\'' || rendered[len(rendered)-1] != '\'' {
		return truncateRenderedLiteral(rendered, maxLen)
	}
	inner := rendered[1 : len(rendered)-1]
	budget := max(maxLen-5, 1)
	cutByte, ok := findTruncateCut(inner, budget, true)
	if !ok {
		return rendered, false
	}
	prefix := inner[:cutByte]
	omitted := inner[cutByte:]
	return fmt.Sprintf("'%s...' %s", prefix, formatOmittedSize(omitted)), true
}

func truncateRenderedLiteral(rendered string, maxLen int) (string, bool) {
	if utf8.RuneCountInString(rendered) <= maxLen {
		return rendered, false
	}
	budget := max(maxLen-3, 1)
	cutByte, ok := findTruncateCut(rendered, budget, false)
	if !ok {
		return rendered, false
	}
	prefix := rendered[:cutByte]
	omitted := rendered[cutByte:]
	ellipsis := "..."
	if strings.HasSuffix(prefix, ",") || strings.HasSuffix(prefix, ":") {
		ellipsis = " ..."
	}
	return fmt.Sprintf("%s%s %s", prefix, ellipsis, formatOmittedSize(omitted)), true
}

func tokenizeForTruncate(s string, isString bool) []truncateToken {
	breakChars := literalBreakChars
	if isString {
		breakChars = stringBreakChars
	}
	tokens := make([]truncateToken, 0, len(s))
	for i := 0; i < len(s); {
		if s[i] == '\\' && i+1 < len(s) {
			r, size := utf8.DecodeRuneInString(s[i+1:])
			tokens = append(tokens, truncateToken{
				start:       i,
				end:         i + 1 + size,
				cols:        2,
				breakBefore: r == 'n' || r == 'r' || r == 't',
			})
			i += 1 + size
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		isSpace := r == ' ' || r == '\t'
		tokens = append(tokens, truncateToken{
			start:       i,
			end:         i + size,
			cols:        1,
			isSpace:     isSpace,
			breakBefore: isSpace,
			breakAfter:  size == 1 && strings.IndexByte(breakChars, s[i]) >= 0,
		})
		i += size
	}
	return tokens
}

func findTruncateCut(s string, budget int, isString bool) (int, bool) {
	tokens := tokenizeForTruncate(s, isString)
	if len(tokens) <= 1 {
		return 0, false
	}
	cumCols := make([]int, len(tokens)+1)
	for i, tok := range tokens {
		cumCols[i+1] = cumCols[i] + tok.cols
	}
	hardMax := 1
	for hardMax < len(tokens) && cumCols[hardMax+1] <= budget {
		hardMax++
	}
	if hardMax >= len(tokens) {
		hardMax = len(tokens) - 1
	}
	minCol := max(budget/2, 1)
	for j := hardMax; j >= 1; j-- {
		if cumCols[j] < minCol {
			break
		}
		if j < len(tokens) && tokens[j].breakBefore {
			trimmed := j
			for trimmed > 0 && tokens[trimmed-1].isSpace {
				trimmed--
			}
			if trimmed > 0 && cumCols[trimmed] >= minCol {
				return tokens[trimmed].start, true
			}
		}
		if tokens[j-1].breakAfter {
			return tokens[j].start, true
		}
	}
	return tokens[hardMax].start, true
}

func formatOmittedSize(omitted string) string {
	n := len(omitted)
	if n >= 1024*1024 {
		return fmt.Sprintf("(+%.1f MB)", float64(n)/(1024*1024))
	}
	if n >= 1024 {
		return fmt.Sprintf("(+%.1f KB)", float64(n)/1024)
	}
	runes := utf8.RuneCountInString(omitted)
	if runes == 1 {
		return "(+1 char)"
	}
	return fmt.Sprintf("(+%d chars)", runes)
}
