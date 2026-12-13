package cfg

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"

	"github.com/cloudboss/unobin/pkg/encoding/ub"
	"github.com/cloudboss/unobin/pkg/structdecode"
)

func DecodeHistorical(target any, raw map[string]any) error {
	value := reflect.ValueOf(target)
	if !value.IsValid() || value.Kind() != reflect.Pointer || value.IsNil() ||
		value.Elem().Kind() != reflect.Struct {
		return errors.New("historical configuration needs a pointer to a struct")
	}
	if err := ub.ValidateObjects(value.Type()); err != nil {
		return err
	}
	value.Elem().SetZero()
	if !usesWrappers(value.Elem().Type(), map[reflect.Type]bool{}) {
		return structdecode.Decode(target, raw)
	}
	return decodeHistoricalValue(value.Elem(), raw)
}

func decodeHistoricalValue(target reflect.Value, raw any) error {
	if raw == nil {
		return nil
	}
	if target.Kind() == reflect.Pointer {
		target.Set(reflect.New(target.Type().Elem()))
		return decodeHistoricalValue(target.Elem(), raw)
	}
	if implementsValue(target.Type()) {
		if target.Type() == nullType {
			return errors.New("historical configuration expected null")
		}
		if target.Type() == anyType {
			target.FieldByName("Value").Set(reflect.ValueOf(raw))
			return nil
		}
		value := target.FieldByName("Value")
		if !value.IsValid() || !value.CanSet() {
			return errors.New("historical configuration has an unsupported wrapper")
		}
		return decodeHistoricalValue(value, raw)
	}
	if target.Kind() == reflect.Interface && target.NumMethod() == 0 {
		target.Set(reflect.ValueOf(raw))
		return nil
	}
	switch target.Kind() {
	case reflect.Struct:
		object, ok := raw.(map[string]any)
		if !ok {
			return errors.New("historical configuration expected an object")
		}
		metadata, err := ub.ObjectMetadata(target.Type())
		if err != nil {
			return err
		}
		seen := map[string]bool{}
		for field := range target.Type().Fields() {
			if !field.IsExported() {
				continue
			}
			if field.Anonymous {
				return fmt.Errorf("historical configuration does not support embedded field %s",
					field.Name)
			}
			name, ok := inputFieldName(field)
			if !ok {
				continue
			}
			seen[name] = true
			if value, present := object[name]; present {
				if err := decodeHistoricalValue(target.FieldByIndex(field.Index), value); err != nil {
					return fmt.Errorf("historical configuration field %s: %w", name, err)
				}
			}
		}
		for _, name := range slices.Sorted(maps.Keys(object)) {
			if !seen[name] && metadata.Remain >= 0 {
				if err := setRemainder(target.Field(metadata.Remain), name, object[name]); err != nil {
					return fmt.Errorf("historical configuration field %s: %w", name, err)
				}
			} else if !seen[name] {
				return errors.New("historical configuration has an unknown field")
			}
		}
		return nil
	case reflect.Slice:
		items, ok := raw.([]any)
		if !ok {
			return decodeHistoricalScalar(target, raw)
		}
		target.Set(reflect.MakeSlice(target.Type(), len(items), len(items)))
		for index, item := range items {
			if err := decodeHistoricalValue(target.Index(index), item); err != nil {
				return err
			}
		}
		return nil
	case reflect.Map:
		object, ok := raw.(map[string]any)
		if !ok || target.Type().Key().Kind() != reflect.String {
			return errors.New("historical configuration expected a string-keyed map")
		}
		target.Set(reflect.MakeMapWithSize(target.Type(), len(object)))
		for _, name := range slices.Sorted(maps.Keys(object)) {
			child := reflect.New(target.Type().Elem()).Elem()
			if err := decodeHistoricalValue(child, object[name]); err != nil {
				return err
			}
			target.SetMapIndex(reflect.ValueOf(name).Convert(target.Type().Key()), child)
		}
		return nil
	}
	return decodeHistoricalScalar(target, raw)
}

func decodeHistoricalScalar(target reflect.Value, raw any) error {
	switch value := raw.(type) {
	case string:
		if target.Type() == reflect.TypeFor[string]() {
			target.SetString(value)
			return nil
		}
	case bool:
		if target.Type() == reflect.TypeFor[bool]() {
			target.SetBool(value)
			return nil
		}
	case int64:
		if target.Type() == reflect.TypeFor[int64]() {
			target.SetInt(value)
			return nil
		}
	case float64:
		if target.Type() == reflect.TypeFor[float64]() &&
			!math.IsNaN(value) && !math.IsInf(value, 0) {
			target.SetFloat(value)
			return nil
		}
	}
	typeOfHolder := reflect.StructOf([]reflect.StructField{{Name: "Value", Type: target.Type()}})
	holder := reflect.New(typeOfHolder)
	if err := structdecode.Decode(holder.Interface(), map[string]any{"value": raw}); err != nil {
		return err
	}
	target.Set(holder.Elem().Field(0))
	return nil
}
