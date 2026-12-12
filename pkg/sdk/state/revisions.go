package state

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ValidatePathSegment verifies that value is a single safe path segment
// with no directory separators, dot traversal, or NUL bytes.
func ValidatePathSegment(label, value string) error {
	if value == "" || value == "." || value == ".." ||
		strings.ContainsAny(value, `/\`+"\x00") {
		return fmt.Errorf("invalid %s %q", label, value)
	}
	return nil
}

// NormalizePrefix validates and normalizes a multi-segment object prefix.
// Leading and trailing slashes are removed; dot segments, backslashes, and
// NUL bytes are rejected.
func NormalizePrefix(prefix string) (string, error) {
	if strings.ContainsAny(prefix, `\`+"\x00") {
		return "", fmt.Errorf("invalid prefix %q", prefix)
	}
	trimmed := strings.Trim(prefix, "/")
	if trimmed == "" {
		return "", nil
	}
	parts := strings.Split(trimmed, "/")
	for _, part := range parts {
		if err := ValidatePathSegment("prefix segment", part); err != nil {
			return "", fmt.Errorf("invalid prefix %q: %w", prefix, err)
		}
	}
	return strings.Join(parts, "/"), nil
}

// ValidateRevision verifies that rev is a safe snapshot revision name.
func ValidateRevision(rev string) error {
	return ValidatePathSegment("revision", rev)
}

func ParseCurrentRevision(body []byte) (string, error) {
	rev := strings.TrimSpace(string(body))
	if ValidateRevision(rev) != nil || strings.ContainsAny(rev, "\r\n") {
		return "", errors.New("invalid current revision")
	}
	return rev, nil
}

func SortRevisions(revisions []string) []string {
	result := slices.Clone(revisions)
	if result == nil {
		result = []string{}
	}
	slices.SortFunc(result, compareRevision)
	return result
}

type parsedRevision struct {
	time   time.Time
	suffix int
	valid  bool
}

func compareRevision(a, b string) int {
	parsedA := parseRevision(a)
	parsedB := parseRevision(b)
	if parsedA.valid != parsedB.valid {
		if parsedA.valid {
			return -1
		}
		return 1
	}
	if parsedA.valid {
		if byTime := parsedA.time.Compare(parsedB.time); byTime != 0 {
			return byTime
		}
		if bySuffix := cmp.Compare(parsedA.suffix, parsedB.suffix); bySuffix != 0 {
			return bySuffix
		}
	}
	return cmp.Compare(a, b)
}

func parseRevision(revision string) parsedRevision {
	base := revision
	suffix := 0
	if before, after, ok := strings.Cut(revision, "_"); ok {
		if !allASCIIDigits(after) {
			return parsedRevision{}
		}
		value, err := strconv.Atoi(after)
		if err != nil || value < 1 {
			return parsedRevision{}
		}
		base = before
		suffix = value
	}
	parsedTime, err := time.Parse(time.RFC3339Nano, base)
	if err != nil {
		return parsedRevision{}
	}
	return parsedRevision{time: parsedTime, suffix: suffix, valid: true}
}

func allASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
