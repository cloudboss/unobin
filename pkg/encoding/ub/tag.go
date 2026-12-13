package ub

import (
	"fmt"
	"strings"

	"github.com/cloudboss/unobin/pkg/lang/parse"
)

// Tag is a field's parsed ub struct tag. Name is the tag's own name
// and may be empty; FieldName resolves the kebab-case fallback.
// Unknown collects options outside the recognized set so the schema
// reader can warn on a typo such as "sensitiv" instead of quietly
// accepting it.
type Tag struct {
	Remain             bool
	remainCount        int
	otherOptions       bool
	Name               string
	Skip               bool
	Omitempty          bool
	Sensitive          bool
	Squash             bool
	AllowNonpersistent bool
	Unknown            []string
}

// ParseTag reads the value of a ub struct tag: a name, possibly
// empty, followed by comma-separated options. A value of exactly "-"
// skips the field. The name and each option are trimmed of spaces;
// omitempty, squash, sensitive, and allow-nonpersistent are the recognized options. Every
// reader of the tag resolves it through here, so the schema a factory
// compiles against and the values it encodes and decodes at run time
// follow one grammar.
func ParseTag(value string) Tag {
	if value == "-" {
		return Tag{Skip: true}
	}
	parts := strings.Split(value, ",")
	t := Tag{Name: strings.TrimSpace(parts[0])}
	for _, opt := range parts[1:] {
		option := strings.TrimSpace(opt)
		if option != "" && option != "remain" {
			t.otherOptions = true
		}
		switch option {
		case "remain":
			t.Remain = true
			t.remainCount++
		case "omitempty":
			t.Omitempty = true
		case "allow-nonpersistent":
			t.AllowNonpersistent = true
		case "sensitive":
			t.Sensitive = true
		case "squash":
			t.Squash = true
		case "":
		default:
			t.Unknown = append(t.Unknown, strings.TrimSpace(opt))
		}
	}
	if !t.Remain {
		t.otherOptions = false
	}
	return t
}

// FieldName is the map key for a field under the ub tag convention:
// the tag's name, or the kebab-cased Go field name when the tag
// names nothing.
func (t Tag) FieldName(goName string) string {
	if t.Name != "" {
		return t.Name
	}
	return parse.PascalToKebab(goName)
}

// ValidateRemain checks options on remainder storage.
func (t Tag) ValidateRemain() error {
	if t.Name != "" {
		return fmt.Errorf("remainder field cannot have an explicit ub name")
	}
	if t.remainCount != 1 {
		return fmt.Errorf("remainder field cannot repeat remain")
	}
	if t.otherOptions {
		return fmt.Errorf("remainder field cannot combine tag options")
	}
	return nil
}
