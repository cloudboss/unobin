package cfg

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"

	"github.com/cloudboss/unobin/pkg/encoding/ub"
	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/structdecode"
)

// Decode populates a fresh instance returned by ct.New() with values
// from raw. Field names use the ub tag name or kebab form (AssumeRole
// reads from "assume-role"). An unknown key in raw is an error.
//
// Plain Go structs support standard scalar, slice, map, pointer, and
// nested struct fields using the same decoding rules as resource
// inputs. Structs that use wrapper types from this package also
// support atomic wrappers (String, Integer, Number, Boolean), List,
// Map, Object, and nested structs: a non-pointer wrapper field is
// required, a pointer to a wrapper is optional and falls back to the
// wrapper's Default when the key is absent, and an anonymous field is
// an error so a field is never silently keyed by its type name.
func Decode(ct Registration, raw map[string]any) (any, error) {
	if ct == nil {
		return nil, errors.New("Decode: configuration registration is nil")
	}
	inst := ct.NewAny()
	if inst == nil {
		return nil, errors.New("Decode: configuration registration has no New")
	}
	if err := ub.ValidateObjects(reflect.TypeOf(inst)); err != nil {
		return nil, err
	}
	v := reflect.ValueOf(inst)
	if v.Kind() != reflect.Pointer || v.Elem().Kind() != reflect.Struct {
		return nil, fmt.Errorf(
			"Decode: New must return a pointer to a struct; got %s", v.Type())
	}
	if !usesWrappers(v.Elem().Type(), map[reflect.Type]bool{}) {
		if err := structdecode.Decode(inst, raw); err != nil {
			return nil, err
		}
		return inst, nil
	}
	errs := &errList{}
	decodeStruct(v.Elem(), raw, "", errs)
	if !errs.ok() {
		return nil, errs.err()
	}
	return inst, nil
}

func usesWrappers(t reflect.Type, visited map[reflect.Type]bool) bool {
	if visited[t] {
		return false
	}
	visited[t] = true
	defer delete(visited, t)
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Map:
		return usesWrappers(t.Elem(), visited)
	}
	if implementsValue(t) {
		return true
	}
	if t.Kind() != reflect.Struct {
		return false
	}
	for f := range t.Fields() {
		if f.IsExported() && usesWrappers(f.Type, visited) {
			return true
		}
	}
	return false
}

type errList struct {
	errs []error
}

func (e *errList) addf(format string, args ...any) {
	e.errs = append(e.errs, fmt.Errorf(format, args...))
}

func (e *errList) ok() bool { return len(e.errs) == 0 }

func (e *errList) err() error {
	return errors.Join(e.errs...)
}

func decodeStruct(s reflect.Value, raw map[string]any, path string, errs *errList) {
	t := s.Type()
	metadata, err := ub.ObjectMetadata(t)
	if err != nil {
		errs.errs = append(errs.errs, err)
		return
	}
	if metadata.Remain >= 0 {
		s.Field(metadata.Remain).SetZero()
	}
	seen := make(map[string]bool)
	for f := range t.Fields() {
		if !f.IsExported() {
			continue
		}
		if f.Anonymous {
			errs.addf(
				"field %s: anonymous field %s is not supported; use a named field",
				joinPath(path, lang.PascalToKebab(f.Name)), f.Type)
			continue
		}
		name, ok := inputFieldName(f)
		if !ok {
			continue
		}
		seen[name] = true
		fieldPath := joinPath(path, name)
		rawVal, present := raw[name]
		decodeField(
			s.FieldByIndex(f.Index), f.Type, rawVal, present, false, fieldPath, errs)
	}
	for _, k := range slices.Sorted(maps.Keys(raw)) {
		if !seen[k] && metadata.Remain >= 0 {
			if err := setRemainder(s.Field(metadata.Remain), k, raw[k]); err != nil {
				errs.addf("field %s: %s", joinPath(path, k), err)
			}
		} else if !seen[k] {
			errs.addf("unknown key %s", joinPath(path, k))
		}
	}
}

func decodeField(
	v reflect.Value,
	t reflect.Type,
	raw any,
	present, optional bool,
	path string,
	errs *errList,
) {
	if t.Kind() == reflect.Pointer {
		if present && raw == nil {
			present = false
		}
		if v.IsNil() {
			if !present {
				return
			}
			v.Set(reflect.New(t.Elem()))
		}
		decodeField(v.Elem(), t.Elem(), raw, present, true, path, errs)
		return
	}
	if implementsValue(t) {
		decodeWrapper(v, t, raw, present, optional, path, errs)
		return
	}
	if t.Kind() == reflect.Struct {
		var sub map[string]any
		if !present {
			if !optional {
				errs.addf("field %s: required", path)
				return
			}
		} else {
			m, ok := raw.(map[string]any)
			if !ok {
				errs.addf("field %s: expected a map, got %s", path,
					lang.TypeMessage(raw))
				return
			}
			sub = m
		}
		decodeStruct(v, sub, path, errs)
		return
	}
	switch t.Kind() {
	case reflect.Slice:
		if !present {
			if !optional {
				errs.addf("field %s: required", path)
			}
			return
		}
		items, ok := raw.([]any)
		if !ok {
			errs.addf("field %s: expected a list, got %s", path, lang.TypeMessage(raw))
			return
		}
		out := reflect.MakeSlice(t, len(items), len(items))
		for i, item := range items {
			decodeField(out.Index(i), t.Elem(), item, true, false, fmt.Sprintf("%s[%d]", path, i), errs)
		}
		v.Set(out)
		return
	case reflect.Map:
		if !present {
			if !optional {
				errs.addf("field %s: required", path)
			}
			return
		}
		items, ok := raw.(map[string]any)
		if !ok || t.Key().Kind() != reflect.String {
			errs.addf("field %s: expected a string-keyed map, got %s", path, lang.TypeMessage(raw))
			return
		}
		out := reflect.MakeMapWithSize(t, len(items))
		for _, key := range slices.Sorted(maps.Keys(items)) {
			item := reflect.New(t.Elem()).Elem()
			decodeField(item, t.Elem(), items[key], true, false, joinPath(path, key), errs)
			out.SetMapIndex(reflect.ValueOf(key).Convert(t.Key()), item)
		}
		v.Set(out)
		return
	}

	if !present {
		if !optional {
			errs.addf("field %s: required", path)
		}
		return
	}
	if t.Kind() == reflect.Interface && t.NumMethod() == 0 {
		if raw == nil {
			v.SetZero()
		} else {
			v.Set(reflect.ValueOf(raw))
		}
		return
	}
	if raw == nil {
		errs.addf("field %s: expected %s, got null", path, typeLabel(t))
		return
	}
	if err := decodeHistoricalValue(v, raw); err != nil {
		errs.addf("field %s: %v", path, err)
	}
}

func decodeWrapper(
	v reflect.Value,
	t reflect.Type,
	raw any,
	present, optional bool,
	path string,
	errs *errList,
) {
	if t.Implements(objectKindType) {
		decodeObject(v, raw, present, optional, path, errs)
		return
	}
	if t.Implements(listKindType) {
		decodeList(v, raw, present, optional, path, errs)
		return
	}
	if t.Implements(mapKindType) {
		decodeMap(v, raw, present, optional, path, errs)
		return
	}
	switch t {
	case stringType:
		decodeString(v, raw, present, optional, path, errs)
	case integerType:
		decodeInteger(v, raw, present, optional, path, errs)
	case numberType:
		decodeNumber(v, raw, present, optional, path, errs)
	case booleanType:
		decodeBoolean(v, raw, present, optional, path, errs)
	case nullType:
		decodeNull(raw, present, optional, path, errs)
	case anyType:
		decodeAny(v, raw, present, optional, path, errs)
	default:
		errs.addf(
			"field %s: wrapper %s is not yet supported by the decoder", path, t)
	}
}

// objectKind, listKind, and mapKind let the decoder identify generic
// wrappers at runtime; each generic instantiation has a distinct
// reflect.Type that direct equality cannot catch.
type (
	objectKind interface{ isUbObject() }
	listKind   interface{ isUbList() }
	mapKind    interface{ isUbMap() }
)

var (
	stringType     = reflect.TypeFor[String]()
	integerType    = reflect.TypeFor[Integer]()
	numberType     = reflect.TypeFor[Number]()
	booleanType    = reflect.TypeFor[Boolean]()
	nullType       = reflect.TypeFor[Null]()
	anyType        = reflect.TypeFor[Any]()
	objectKindType = reflect.TypeFor[objectKind]()
	listKindType   = reflect.TypeFor[listKind]()
	mapKindType    = reflect.TypeFor[mapKind]()
)

func decodeObject(
	v reflect.Value,
	raw any,
	present, optional bool,
	path string,
	errs *errList,
) {
	if !present {
		if !optional {
			errs.addf("field %s: required", path)
		}
		return
	}
	sub, ok := raw.(map[string]any)
	if !ok {
		errs.addf("field %s: expected a map, got %s", path, lang.TypeMessage(raw))
		return
	}
	inner := v.FieldByName("Value")
	if inner.Kind() != reflect.Struct {
		errs.addf(
			"field %s: Object[T] requires T to be a struct, got %s",
			path, inner.Type())
		return
	}
	decodeStruct(inner, sub, path, errs)

	validateField := v.FieldByName("Validate")
	if !validateField.IsNil() {
		runValidate(
			validateField.Interface().(Validator), inner.Interface(), path, errs)
	}
}

func decodeList(
	v reflect.Value,
	raw any,
	present, optional bool,
	path string,
	errs *errList,
) {
	valueField := v.FieldByName("Value")
	defaultField := v.FieldByName("Default")
	element := v.FieldByName("Element")
	if !present {
		if !optional {
			errs.addf("field %s: required", path)
			return
		}
		if defaultField.Len() > 0 {
			valueField.Set(cloneDefaultValue(defaultField))
			validateField := v.FieldByName("Validate")
			if !validateField.IsNil() {
				runValidate(
					validateField.Interface().(Validator), valueField.Interface(), path, errs)
			}
		}
		return
	}
	arr, ok := raw.([]any)
	if !ok {
		errs.addf("field %s: expected a list, got %s", path, lang.TypeMessage(raw))
		return
	}
	out := reflect.MakeSlice(valueField.Type(), 0, len(arr))
	for i, item := range arr {
		elem := cloneDefaultValue(element)
		itemPath := fmt.Sprintf("%s[%d]", path, i)
		decodeField(elem, element.Type(), item, true, false, itemPath, errs)
		out = reflect.Append(out, elem)
	}
	valueField.Set(out)

	validateField := v.FieldByName("Validate")
	if !validateField.IsNil() {
		runValidate(
			validateField.Interface().(Validator), valueField.Interface(), path, errs)
	}
}

func decodeMap(
	v reflect.Value,
	raw any,
	present, optional bool,
	path string,
	errs *errList,
) {
	valueField := v.FieldByName("Value")
	defaultField := v.FieldByName("Default")
	element := v.FieldByName("Element")
	if !present {
		if !optional {
			errs.addf("field %s: required", path)
			return
		}
		if defaultField.Len() > 0 {
			valueField.Set(cloneDefaultValue(defaultField))
			validateField := v.FieldByName("Validate")
			if !validateField.IsNil() {
				runValidate(
					validateField.Interface().(Validator), valueField.Interface(), path, errs)
			}
		}
		return
	}
	m, ok := raw.(map[string]any)
	if !ok {
		errs.addf("field %s: expected a map, got %s", path, lang.TypeMessage(raw))
		return
	}
	out := reflect.MakeMapWithSize(valueField.Type(), len(m))
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		elem := cloneDefaultValue(element)
		itemPath := fmt.Sprintf("%s[%q]", path, k)
		decodeField(elem, element.Type(), m[k], true, false, itemPath, errs)
		out.SetMapIndex(reflect.ValueOf(k), elem)
	}
	valueField.Set(out)

	validateField := v.FieldByName("Validate")
	if !validateField.IsNil() {
		runValidate(
			validateField.Interface().(Validator), valueField.Interface(), path, errs)
	}
}

func decodeString(
	v reflect.Value,
	raw any,
	present, optional bool,
	path string,
	errs *errList,
) {
	w := v.Addr().Interface().(*String)
	if !present {
		if !optional {
			errs.addf("field %s: required", path)
			return
		}
		w.Value = w.Default
	} else {
		s, ok := raw.(string)
		if !ok {
			errs.addf("field %s: expected a string, got %s", path,
				lang.TypeMessage(raw))
			return
		}
		w.Value = s
	}
	runValidate(w.Validate, w.Value, path, errs)
}

func decodeInteger(
	v reflect.Value,
	raw any,
	present, optional bool,
	path string,
	errs *errList,
) {
	w := v.Addr().Interface().(*Integer)
	if !present {
		if !optional {
			errs.addf("field %s: required", path)
			return
		}
		w.Value = w.Default
	} else {
		switch n := raw.(type) {
		case int64:
			w.Value = n
		case int:
			w.Value = int64(n)
		case int32:
			w.Value = int64(n)
		default:
			errs.addf("field %s: expected an integer, got %s", path,
				lang.TypeMessage(raw))
			return
		}
	}
	runValidate(w.Validate, w.Value, path, errs)
}

func decodeNumber(
	v reflect.Value,
	raw any,
	present, optional bool,
	path string,
	errs *errList,
) {
	w := v.Addr().Interface().(*Number)
	if !present {
		if !optional {
			errs.addf("field %s: required", path)
			return
		}
		w.Value = w.Default
	} else {
		switch n := raw.(type) {
		case float64:
			w.Value = n
		case float32:
			w.Value = float64(n)
		case int64:
			w.Value = float64(n)
		case int:
			w.Value = float64(n)
		case int32:
			w.Value = float64(n)
		default:
			errs.addf("field %s: expected a number, got %s", path,
				lang.TypeMessage(raw))
			return
		}
		if math.IsNaN(w.Value) || math.IsInf(w.Value, 0) {
			errs.addf("field %s: expected a finite number", path)
			return
		}
	}
	runValidate(w.Validate, w.Value, path, errs)
}

func decodeBoolean(
	v reflect.Value,
	raw any,
	present, optional bool,
	path string,
	errs *errList,
) {
	w := v.Addr().Interface().(*Boolean)
	if !present {
		if !optional {
			errs.addf("field %s: required", path)
			return
		}
		w.Value = w.Default
	} else {
		b, ok := raw.(bool)
		if !ok {
			errs.addf("field %s: expected a boolean, got %s", path,
				lang.TypeMessage(raw))
			return
		}
		w.Value = b
	}
}

func decodeNull(
	raw any,
	present, optional bool,
	path string,
	errs *errList,
) {
	if !present {
		if !optional {
			errs.addf("field %s: required", path)
		}
		return
	}
	if raw != nil {
		errs.addf("field %s: expected null, got %s", path, lang.TypeMessage(raw))
	}
}

func decodeAny(
	v reflect.Value,
	raw any,
	present, optional bool,
	path string,
	errs *errList,
) {
	w := v.Addr().Interface().(*Any)
	if !present {
		if !optional {
			errs.addf("field %s: required", path)
			return
		}
		w.Value = nil
	} else {
		w.Value = raw
	}
	runValidate(w.Validate, w.Value, path, errs)
}

func cloneDefaultValue(v reflect.Value) reflect.Value {
	if !v.IsValid() {
		return v
	}
	switch v.Kind() {
	case reflect.Slice:
		if v.IsNil() {
			return v
		}
		out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		for i := range v.Len() {
			out.Index(i).Set(cloneDefaultValue(v.Index(i)))
		}
		return out
	case reflect.Map:
		if v.IsNil() {
			return v
		}
		out := reflect.MakeMapWithSize(v.Type(), v.Len())
		iter := v.MapRange()
		for iter.Next() {
			out.SetMapIndex(iter.Key(), cloneDefaultValue(iter.Value()))
		}
		return out
	case reflect.Pointer:
		if v.IsNil() {
			return v
		}
		out := reflect.New(v.Type().Elem())
		out.Elem().Set(cloneDefaultValue(v.Elem()))
		return out
	case reflect.Struct:
		out := reflect.New(v.Type()).Elem()
		out.Set(v)
		for i := range v.NumField() {
			if out.Field(i).CanSet() {
				out.Field(i).Set(cloneDefaultValue(v.Field(i)))
			}
		}
		return out
	default:
		return v
	}
}

func runValidate(v Validator, value any, path string, errs *errList) {
	if v == nil {
		return
	}
	if err := v.Check(value); err != nil {
		errs.addf("field %s: %s", path, err)
	}
}

func joinPath(parent, child string) string {
	if parent == "" {
		return child
	}
	return parent + "." + child
}

func setRemainder(extra reflect.Value, name string, value any) error {
	if extra.IsNil() {
		extra.Set(reflect.MakeMap(extra.Type()))
	}
	elemType := extra.Type().Elem()
	item := reflect.Zero(elemType)
	if value != nil {
		rv := reflect.ValueOf(value)
		if !rv.Type().ConvertibleTo(elemType) {
			return fmt.Errorf("expected %s, got %s", elemType, lang.TypeMessage(value))
		}
		item = rv.Convert(elemType)
	}
	extra.SetMapIndex(reflect.ValueOf(name).Convert(extra.Type().Key()), item)
	return nil
}
