package ub

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sync"
)

type structField struct {
	name      string
	index     int
	omitempty bool
}

// Object describes the declared names and remainder storage of a Go struct.
type Object struct {
	Fields        map[string]int
	Remain        int
	orderedFields []structField
}

type objectMetadataResult struct {
	meta Object
	err  error
}

type validateObjectsResult struct {
	err error
}

var (
	objectMetadataCache  sync.Map
	validateObjectsCache sync.Map
)

// ObjectMetadata validates one struct's declaration.
func ObjectMetadata(t reflect.Type) (Object, error) {
	if cached, ok := objectMetadataCache.Load(t); ok {
		res := cached.(objectMetadataResult)
		return res.meta, res.err
	}
	m, err := computeObjectMetadata(t)
	objectMetadataCache.Store(t, objectMetadataResult{meta: m, err: err})
	return m, err
}

func computeObjectMetadata(t reflect.Type) (Object, error) {
	m := Object{
		Fields:        make(map[string]int),
		Remain:        -1,
		orderedFields: make([]structField, 0, t.NumField()),
	}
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
		m.orderedFields = append(m.orderedFields, structField{
			name:      name,
			index:     i,
			omitempty: tag.Omitempty,
		})
	}
	for _, name := range slices.Sorted(maps.Keys(ambiguous)) {
		return m, fmt.Errorf("%s: ambiguous declared name %q", t, name)
	}
	return m, nil
}

// ValidateObjects checks remainder declarations through a type graph.
func ValidateObjects(t reflect.Type) error {
	if t == nil {
		return nil
	}
	if cached, ok := validateObjectsCache.Load(t); ok {
		return cached.(validateObjectsResult).err
	}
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
	err := visit(t)
	validateObjectsCache.Store(t, validateObjectsResult{err: err})
	return err
}
