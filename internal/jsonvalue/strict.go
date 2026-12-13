package jsonvalue

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"io"
	"unicode/utf8"
)

const (
	maxStrictDepth  = 256
	maxStrictValues = 100_000
)

// CheckStrict applies the value limit for one input document.
func CheckStrict(data []byte) error {
	return checkDocument(data, maxStrictValues)
}

// CheckStored validates the complete plan or snapshot. The number of
// declarations in a stack is independent of the limit for one input.
func CheckStored(data []byte) error {
	return checkDocument(data, 0)
}

func checkDocument(data []byte, maxValues int) error {
	if !utf8.Valid(data) {
		return errors.New("invalid UTF-8 in JSON document")
	}
	decoder := jsontext.NewDecoder(bytes.NewBuffer(data))
	values := 0
	for {
		depth := decoder.StackDepth()
		parent, index := decoder.StackIndex(depth)
		token, err := decoder.ReadToken()
		if err != nil {
			if errors.Is(err, jsontext.ErrDuplicateName) {
				return errors.New("duplicate or invalid JSON member")
			}
			return errors.New("invalid JSON value")
		}
		// Object names occupy the even positions in a JSON object.
		name := parent == jsontext.KindBeginObject && index%2 == 0
		if !name && token.Kind() != jsontext.KindEndArray && token.Kind() != jsontext.KindEndObject {
			values++
			if decoder.StackDepth() > maxStrictDepth || maxValues > 0 && values > maxValues {
				return errors.New("JSON document exceeds limits")
			}
		}
		if decoder.StackDepth() == 0 {
			break
		}
	}
	if _, err := decoder.ReadToken(); err != io.EOF {
		return errors.New("invalid JSON document")
	}
	return nil
}
