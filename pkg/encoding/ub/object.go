package ub

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
)

// Object describes the declared names and remainder storage of a Go struct.
type Object struct {
	Fields map[string]int
	Remain int
}

// ObjectMetadata validates one struct's declaration.
func ObjectMetadata(t reflect.Type) (Object, error) {
	m := Object{Fields: make(map[string]int), Remain: -1}
	ambiguous := map[string]bool{}
	for i := range t.NumField() {
		f := t.Field(i)
		tag := ParseTag(f.Tag.Get("ub"))
		if tag.Remain {
			if err := tag.ValidateRemain(); err != nil {
				return m, fmt.Errorf("%s.%s: %w", t, f.Name, err)
			}
			if !f.IsExported() || f.Anonymous {
				return m, fmt.Errorf("%s.%s: remainder field must be exported and non-anonymous", t, f.Name)
			}
			ft := f.Type
			if ft.Kind() != reflect.Map || ft.Key().Kind() != reflect.String ||
				ft.Elem().Kind() != reflect.Interface || ft.Elem().NumMethod() != 0 {
				return m, fmt.Errorf(
					"%s.%s: remainder field must be a string-keyed map of opaque values", t, f.Name,
				)
			}
			if m.Remain >= 0 {
				return m, fmt.Errorf("%s: multiple remainder fields: %s, %s", t, t.Field(m.Remain).Name, f.Name)
			}
			m.Remain = i
			continue
		}
		if !f.IsExported() || tag.Skip {
			continue
		}
		name := tag.FieldName(f.Name)
		if _, ok := m.Fields[name]; ok {
			ambiguous[name] = true
		}
		m.Fields[name] = i
	}
	for _, name := range slices.Sorted(maps.Keys(ambiguous)) {
		return m, fmt.Errorf("%s: ambiguous declared name %q", t, name)
	}
	return m, nil
}

// ValidateObjects checks remainder declarations through a type graph.
func ValidateObjects(t reflect.Type) error {
	seen := map[reflect.Type]bool{}
	var visit func(reflect.Type) error
	visit = func(t reflect.Type) error {
		if t == nil || seen[t] {
			return nil
		}
		seen[t] = true
		switch t.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
			return visit(t.Elem())
		case reflect.Struct:
			if _, err := ObjectMetadata(t); err != nil {
				return err
			}
			for f := range t.Fields() {
				if f.IsExported() && !ParseTag(f.Tag.Get("ub")).Skip {
					if err := visit(f.Type); err != nil {
						return fmt.Errorf("%s.%s: %w", t, f.Name, err)
					}
				}
			}
		}
		return nil
	}
	return visit(t)
}
