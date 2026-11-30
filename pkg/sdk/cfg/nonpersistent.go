package cfg

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/cloudboss/unobin/pkg/encoding/ub"
	"github.com/cloudboss/unobin/pkg/typecheck"
)

func NonpersistentPaths(t reflect.Type) ([]string, error) {
	var paths []string
	err := nonpersistentPaths(t, nil, map[reflect.Type]bool{}, &paths)
	slices.Sort(paths)
	return slices.Compact(paths), err
}

func nonpersistentPaths(
	t reflect.Type, path []string, visiting map[reflect.Type]bool, paths *[]string,
) error {
	if t == nil {
		return nil
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if visiting[t] {
		return nil
	}
	visiting[t] = true
	defer delete(visiting, t)
	if implementsValue(t) {
		switch {
		case t.Implements(objectKindType):
			value, ok := t.FieldByName("Value")
			if ok {
				return nonpersistentPaths(value.Type, path, visiting, paths)
			}
		case t.Implements(listKindType), t.Implements(mapKindType):
			value, ok := t.FieldByName("Element")
			if ok {
				return nonpersistentPaths(value.Type, appendPath(path, "*"), visiting, paths)
			}
		}
		return nil
	}
	switch t.Kind() {
	case reflect.Slice, reflect.Array, reflect.Map:
		return nonpersistentPaths(t.Elem(), appendPath(path, "*"), visiting, paths)
	case reflect.Struct:
		for field := range t.Fields() {
			if !field.IsExported() {
				continue
			}
			tag := ub.ParseTag(field.Tag.Get("ub"))
			if tag.Skip || tag.Remain {
				continue
			}
			if len(tag.Unknown) > 0 {
				return fmt.Errorf("field %s: unknown ub option %q", field.Name, tag.Unknown[0])
			}
			fieldPath := appendPath(path, tag.FieldName(field.Name))
			if tag.AllowNonpersistent {
				*paths = append(*paths, strings.Join(fieldPath, "."))
			}
			if err := nonpersistentPaths(field.Type, fieldPath, visiting, paths); err != nil {
				return err
			}
		}
	}
	return nil
}

func appendPath(path []string, name string) []string {
	return append(append([]string{}, path...), name)
}

func ValidateNonpersistentPaths(fields []typecheck.ObjectField, paths []string) error {
	root := typecheck.TObject(fields)
	for _, path := range paths {
		current := root
		for segment := range strings.SplitSeq(path, ".") {
			current = current.Unwrap()
			if segment == "*" && (current.Kind == typecheck.List || current.Kind == typecheck.Map) &&
				current.Elem != nil {
				current = *current.Elem
				continue
			}
			found := false
			if segment != "" && segment != "*" && current.Kind == typecheck.Object {
				for _, field := range current.Fields {
					if field.Name == segment {
						current, found = field.Type, true
						break
					}
				}
			}
			if !found {
				return fmt.Errorf("nonpersistent permission path %q does not identify a configuration field", path)
			}
		}
	}
	return nil
}
