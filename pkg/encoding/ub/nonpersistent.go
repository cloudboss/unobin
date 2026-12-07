package ub

import (
	"errors"
	"reflect"
	"sync"
)

var nonpersistentTagCache sync.Map

type nonpersistentResult struct {
	err error
}

func RejectNonpersistentTag(t reflect.Type) error {
	if t == nil {
		return nil
	}
	if cached, ok := nonpersistentTagCache.Load(t); ok {
		return cached.(nonpersistentResult).err
	}
	err := rejectNonpersistentTag(t, map[reflect.Type]bool{})
	nonpersistentTagCache.Store(t, nonpersistentResult{err: err})
	return err
}

func rejectNonpersistentTag(t reflect.Type, seen map[reflect.Type]bool) error {
	if t == nil || seen[t] {
		return nil
	}
	seen[t] = true
	switch t.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Array:
		return rejectNonpersistentTag(t.Elem(), seen)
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
			if err := rejectNonpersistentTag(field.Type, seen); err != nil {
				return err
			}
		}
	}
	return nil
}
