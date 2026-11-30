// Package structdecode decodes UB object values into ordinary Go structs.
package structdecode

import (
	"fmt"
	"reflect"

	"github.com/go-viper/mapstructure/v2"

	"github.com/cloudboss/unobin/pkg/encoding/ub"
	"github.com/cloudboss/unobin/pkg/lang"
)

// Decode fills v's exported fields from inputs using ub struct tags. A field's
// key is the tag name, or the kebab-cased field name when the tag has no name.
// String values like "30s" decode into time.Duration fields. v must be a
// non-nil pointer to a struct.
func Decode(v any, inputs map[string]any) error {
	if v == nil {
		return fmt.Errorf("decode: nil destination")
	}
	if err := validateDestination(v); err != nil {
		return err
	}
	if err := ub.ValidateObjects(reflect.TypeOf(v)); err != nil {
		return err
	}
	return decodeInto(v, inputs)
}

func decodeInto(v any, inputs any) error {
	decoder, err := mapstructure.NewDecoder(&mapstructure.DecoderConfig{
		Result:      v,
		TagName:     "ub",
		MatchName:   matchUBName,
		ErrorUnused: true,
		DecodeHook: mapstructure.ComposeDecodeHookFunc(
			mapstructure.DecodeHookFuncValue(decodeOpenObject),
			mapstructure.StringToTimeDurationHookFunc(),
			integerDecodeHook,
		),
		WeaklyTypedInput: false,
	})
	if err != nil {
		return err
	}
	return decoder.Decode(inputs)
}

func validateDestination(v any) error {
	t := reflect.TypeOf(v)
	if t == nil || t.Kind() != reflect.Pointer || t.Elem().Kind() != reflect.Struct {
		return fmt.Errorf("decode: destination must be a non-nil pointer to a struct")
	}
	if reflect.ValueOf(v).IsNil() {
		return fmt.Errorf("decode: destination must be a non-nil pointer to a struct")
	}
	return nil
}

// matchUBName matches a map key to a struct field by unobin's kebab convention.
// fieldName is the tag name when present, otherwise the Go field name.
func matchUBName(mapKey, fieldName string) bool {
	return mapKey == lang.PascalToKebab(fieldName)
}

func decodeOpenObject(from, to reflect.Value) (any, error) {
	if to.Kind() != reflect.Struct || from.Kind() != reflect.Map {
		return from.Interface(), nil
	}
	metadata, err := ub.ObjectMetadata(to.Type())
	if err != nil {
		return nil, err
	}
	if metadata.Remain < 0 {
		return from.Interface(), nil
	}
	result := reflect.New(to.Type()).Elem()
	result.Set(to)
	result.Field(metadata.Remain).SetZero()
	extra := result.Field(metadata.Remain)
	iter := from.MapRange()
	for iter.Next() {
		key := iter.Key()
		if key.Kind() != reflect.String {
			return nil, fmt.Errorf("object key must be string")
		}
		name := key.String()
		if index, ok := metadata.Fields[name]; ok {
			field := result.Field(index).Addr().Interface()
			if err := decodeInto(field, iter.Value().Interface()); err != nil {
				return nil, fmt.Errorf("%s.%s: %w", to.Type(), name, err)
			}
		} else {
			if extra.IsNil() {
				extra.Set(reflect.MakeMap(extra.Type()))
			}
			value := iter.Value()
			if value.Kind() == reflect.Interface && value.IsNil() {
				value = reflect.Zero(extra.Type().Elem())
			} else {
				value = value.Convert(extra.Type().Elem())
			}
			extra.SetMapIndex(key.Convert(extra.Type().Key()), value)
		}
	}
	return result.Interface(), nil
}
