package jsonvalue

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"unicode/utf8"
)

const (
	maxStrictDepth  = 256
	maxStrictTokens = 100000
)

// CheckStrict verifies that data is one valid UTF-8 JSON document without
// duplicate object keys, trailing tokens, or excessive nesting.
func CheckStrict(data []byte) error {
	if !utf8.Valid(data) {
		return errors.New("invalid UTF-8 in JSON document")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	remaining := maxStrictTokens
	if err := checkJSONValue(decoder, 0, &remaining); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("invalid JSON document")
	}
	return nil
}

func checkJSONValue(decoder *json.Decoder, depth int, remaining *int) error {
	*remaining--
	if depth > maxStrictDepth || *remaining < 0 {
		return errors.New("JSON document exceeds limits")
	}
	token, err := decoder.Token()
	if err != nil {
		return errors.New("invalid JSON value")
	}
	delimiter, container := token.(json.Delim)
	if !container {
		return nil
	}
	if delimiter != '{' && delimiter != '[' {
		return errors.New("invalid JSON container")
	}
	var keys map[string]bool
	if delimiter == '{' {
		keys = map[string]bool{}
	}
	for decoder.More() {
		if delimiter == '{' {
			key, err := decoder.Token()
			if err != nil {
				return errors.New("invalid JSON member")
			}
			name, ok := key.(string)
			if !ok || keys[name] {
				return errors.New("duplicate or invalid JSON member")
			}
			keys[name] = true
		}
		if err := checkJSONValue(decoder, depth+1, remaining); err != nil {
			return err
		}
	}
	closing, err := decoder.Token()
	if err != nil || delimiter == '{' && closing != json.Delim('}') ||
		delimiter == '[' && closing != json.Delim(']') {
		return errors.New("invalid JSON container ending")
	}
	return nil
}
