package document

import (
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/cloudboss/unobin/internal/jsonvalue"
)

const (
	maxBytes  = 16 << 20
	maxDepth  = 256
	maxValues = 100000
)

var (
	integerPattern = regexp.MustCompile(`^[-+]?(?:[0-9]+|0o[0-7]+|0x[0-9a-fA-F]+)$`)
	floatPattern   = regexp.MustCompile(
		`^[-+]?(?:\.[0-9]+|[0-9]+(?:\.[0-9]*)?)(?:[eE][-+]?[0-9]+)?$`,
	)
)

func DecodeJSON(text string) (any, error) {
	if err := checkText(text); err != nil {
		return nil, err
	}
	if err := jsonvalue.CheckStrict([]byte(text)); err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, errors.New("invalid JSON document")
	}
	return normalizeJSON(value)
}

func normalizeJSON(value any) (any, error) {
	switch v := value.(type) {
	case json.Number:
		text := v.String()
		if text != "-0" && !strings.ContainsAny(text, ".eE") {
			return parseInteger(text)
		}
		return parseFloat(text)
	case map[string]any:
		for key, item := range v {
			converted, err := normalizeJSON(item)
			if err != nil {
				return nil, err
			}
			v[key] = converted
		}
	case []any:
		for i, item := range v {
			converted, err := normalizeJSON(item)
			if err != nil {
				return nil, err
			}
			v[i] = converted
		}
	}
	return value, nil
}

func checkText(text string) error {
	if len(text) > maxBytes {
		return errors.New("document exceeds size limit")
	}
	if !utf8.ValidString(text) {
		return errors.New("document is not valid UTF-8")
	}
	return nil
}

func parseInteger(text string) (int64, error) {
	base := 10
	digits := strings.TrimLeft(text, "+-")
	if strings.HasPrefix(digits, "0o") || strings.HasPrefix(digits, "0x") {
		base = 8
		if digits[1] == 'x' {
			base = 16
		}
		text = text[:len(text)-len(digits)] + digits[2:]
	}
	value, err := strconv.ParseInt(text, base, 64)
	if err != nil {
		return 0, errors.New("integer is outside the signed 64-bit range")
	}
	return value, nil
}

func parseFloat(text string) (float64, error) {
	value, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsInf(value, 0) || math.IsNaN(value) {
		return 0, errors.New("number is outside the finite binary64 range")
	}
	if value == 0 {
		mantissa, _, _ := strings.Cut(strings.ToLower(text), "e")
		if strings.ContainsAny(mantissa, "123456789") {
			return 0, errors.New("number is outside the finite binary64 range")
		}
	}
	return value, nil
}
