// Package structdecode decodes UB object values into ordinary Go structs.
package structdecode

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/go-viper/mapstructure/v2"

	"github.com/cloudboss/unobin/pkg/encoding/ub"
	"github.com/cloudboss/unobin/pkg/lang"
)

var durationType = reflect.TypeFor[time.Duration]()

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
	if inputs != nil {
		dst := reflect.ValueOf(v).Elem()
		metadata, err := ub.ObjectMetadata(dst.Type())
		if err != nil {
			return err
		}
		if metadata.Remain >= 0 || !hasAnonymousField(dst.Type()) {
			decoded, err := decodeObject(reflect.ValueOf(inputs), dst)
			if err != nil {
				return err
			}
			dst.Set(reflect.ValueOf(decoded))
			return nil
		}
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
			mapstructure.DecodeHookFuncValue(decodeObject),
			integerDecodeHook,
			stringToTimeDurationHook,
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

func stringToTimeDurationHook(from, to reflect.Value) (any, error) {
	if to.Type() != durationType {
		return from.Interface(), nil
	}
	raw, ok := from.Interface().(string)
	if !ok {
		return from.Interface(), nil
	}
	return time.ParseDuration(raw)
}

func hasAnonymousField(t reflect.Type) bool {
	for field := range t.Fields() {
		if field.Anonymous {
			return true
		}
	}
	return false
}

func decodeObject(from, to reflect.Value) (any, error) {
	if to.Kind() != reflect.Struct || from.Kind() != reflect.Map {
		return from.Interface(), nil
	}
	metadata, err := ub.ObjectMetadata(to.Type())
	if err != nil {
		return nil, err
	}
	if metadata.Remain < 0 && hasAnonymousField(to.Type()) {
		return from.Interface(), nil
	}
	result := reflect.New(to.Type()).Elem()
	result.Set(to)
	if metadata.Remain >= 0 {
		result.Field(metadata.Remain).SetZero()
	}

	type mapEntry struct {
		name string
		key  reflect.Value
		val  reflect.Value
	}
	entries := make([]mapEntry, 0, from.Len())
	iter := from.MapRange()
	for iter.Next() {
		key := iter.Key()
		if key.Kind() != reflect.String {
			return nil, fmt.Errorf("object key must be string")
		}
		entries = append(entries, mapEntry{
			name: key.String(),
			key:  key,
			val:  iter.Value(),
		})
	}
	slices.SortFunc(entries, func(a, b mapEntry) int {
		return strings.Compare(a.name, b.name)
	})

	var unknown []string
	for _, entry := range entries {
		if index, ok := metadata.Fields[entry.name]; ok {
			field := result.Field(index).Addr().Interface()
			if err := decodeInto(field, entry.val.Interface()); err != nil {
				return nil, fmt.Errorf("%s.%s: %w", to.Type(), to.Type().Field(index).Name, err)
			}
			continue
		}
		if metadata.Remain < 0 {
			unknown = append(unknown, entry.name)
			continue
		}
		extra := result.Field(metadata.Remain)
		if extra.IsNil() {
			extra.Set(reflect.MakeMap(extra.Type()))
		}
		value := entry.val
		if value.Kind() == reflect.Interface && value.IsNil() {
			value = reflect.Zero(extra.Type().Elem())
		} else {
			value = value.Convert(extra.Type().Elem())
		}
		extra.SetMapIndex(entry.key.Convert(extra.Type().Key()), value)
	}
	if len(unknown) > 0 {
		return nil, fmt.Errorf(
			"decoding failed due to the following error(s):\n\n'%s' has invalid keys: %s",
			to.Type(),
			strings.Join(unknown, ", "),
		)
	}
	return result.Interface(), nil
}
