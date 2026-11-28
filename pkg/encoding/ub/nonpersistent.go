package ub

import (
	"errors"
	"reflect"
)

func RejectNonpersistentTag(t reflect.Type) error {
	return rejectNonpersistentTag(t, map[reflect.Type]bool{})
}

func rejectNonpersistentTag(t reflect.Type, visiting map[reflect.Type]bool) error {
	if t == nil || visiting[t] {
		return nil
	}
	visiting[t] = true
	defer delete(visiting, t)
	switch t.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Array:
		return rejectNonpersistentTag(t.Elem(), visiting)
	case reflect.Struct:
		for field := range t.Fields() {
			if !field.IsExported() {
				continue
			}
			tag := ParseTag(field.Tag.Get("ub"))
			if tag.Skip {
				continue
			}
			if tag.AllowNonpersistent {
				return errors.New("allow-nonpersistent option is only valid on configuration fields")
			}
			if err := rejectNonpersistentTag(field.Type, visiting); err != nil {
				return err
			}
		}
	}
	return nil
}
