package runtime

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/cloudboss/unobin/pkg/asset"
	"github.com/cloudboss/unobin/pkg/diagnostic"
	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/sdk/cfg"
	"github.com/cloudboss/unobin/pkg/typecheck"
)

func decodeLibraryConfig(lib *Library, raw map[string]any) (any, error) {
	value, err := newEvaluatedValue(raw)
	if err != nil {
		return nil, err
	}
	value, err = configurationWithDefaults(lib, value)
	if err != nil {
		return nil, err
	}
	values, err := value.ordinaryMap()
	if err != nil {
		return nil, err
	}
	return decodeLibraryConfigWith(lib, values, nil, nil)
}

func decodeLibraryConfigWith(
	lib *Library,
	values map[string]any,
	resolve func(map[string]any) (map[string]any, error),
	assetCache *asset.Cache,
) (any, error) {
	if lib == nil || lib.Configuration == nil {
		return nil, errors.New("library declares no configuration")
	}
	if err := validateNonpersistentConfigurationAPI(lib); err != nil {
		return nil, err
	}
	if schema := lib.Schema; schema != nil && schema.HasConfiguration {
		if len(schema.ConfigurationFields) > 0 {
			if err := checkConfigObject(schema.ConfigurationFields, values, schema); err != nil {
				return nil, err
			}
		}
		if err := checkConfigConstraints(schema.ConfigurationConstraints, values, assetCache); err != nil {
			return nil, err
		}
	}
	if resolve != nil {
		var err error
		values, err = resolve(values)
		if err != nil {
			return nil, err
		}
	}
	decoded, err := cfg.Decode(lib.Configuration, values)
	if err != nil {
		return nil, err
	}
	return decoded, nil
}

func configurationWithDefaults(lib *Library, value *evaluatedValue) (*evaluatedValue, error) {
	if lib == nil || lib.Schema == nil || !lib.Schema.HasConfiguration {
		return value, nil
	}
	for _, spec := range lib.Schema.ConfigurationDefaults {
		path, ok := strings.CutPrefix(spec.Field, "input.")
		if spec.Optional || !ok || path == "" {
			continue
		}
		expr, err := lang.ParseExpr("default", []byte(spec.Value))
		if err != nil {
			return nil, fmt.Errorf("field %q: invalid default: %w", path, err)
		}
		def, err := evaluate(expr, &EvalContext{})
		if err != nil {
			return nil, fmt.Errorf("field %q: invalid default: %w", path, err)
		}
		value = withConfigDefault(value, strings.Split(path, "."), def)
	}
	return value, nil
}

func withConfigDefault(object *evaluatedValue, path []string, def *evaluatedValue) *evaluatedValue {
	if object.kind != valueObject || object.pendingDomain {
		return object
	}
	key := path[0]
	child, exists := object.members[key]
	if len(path) == 1 {
		if exists {
			return object
		}
		child = def
	} else {
		if !exists {
			return object
		}
		updated := withConfigDefault(child, path[1:], def)
		if updated == child {
			return object
		}
		child = updated
	}

	result := *object
	result.members = make(map[string]*evaluatedValue, len(object.members)+1)
	maps.Copy(result.members, object.members)
	result.members[key] = child
	return &result
}

func checkConfigObject(
	fields []typecheck.ObjectField,
	values map[string]any,
	schema *LibrarySchema,
) error {
	declared := map[string]typecheck.ObjectField{}
	for _, field := range fields {
		declared[field.Name] = field
		value, present := values[field.Name]
		if !present {
			if field.Optional || field.Defaulted || configFieldOptional(field.Name, schema) {
				continue
			}
			return fmt.Errorf("field %q: required but not provided", field.Name)
		}
		if value == nil {
			if field.Optional || typecheck.Assignable(field.Type, typecheck.TNull()) {
				continue
			}
			return fmt.Errorf("field %q: required but is null", field.Name)
		}
		if err := checkConfigValue(field.Type, value); err != nil {
			return diagnostic.Context(fmt.Sprintf("field %q", field.Name), err)
		}
	}
	for name := range values {
		if _, ok := declared[name]; !ok && (schema == nil || !schema.ConfigurationOpen) {
			return fmt.Errorf("unknown field %q", name)
		}
	}
	return nil
}

func configFieldOptional(name string, schema *LibrarySchema) bool {
	if schema == nil {
		return false
	}
	want := "input." + name
	for _, spec := range schema.ConfigurationDefaults {
		if spec.Optional && spec.Field == want {
			return true
		}
	}
	return false
}

func checkConfigValue(t typecheck.Type, value any) error {
	if t.Kind == typecheck.Optional {
		if value == nil {
			return nil
		}
		t = t.Unwrap()
	}
	switch t.Kind {
	case typecheck.Unknown, typecheck.Opaque:
		return nil
	case typecheck.String:
		if _, ok := value.(string); ok {
			return nil
		}
		return fmt.Errorf("expected string, got %s", lang.TypeMessage(value))
	case typecheck.AssetPath:
		switch value.(type) {
		case string, asset.PathRef:
			return nil
		}
		return fmt.Errorf("expected asset-path, got %s", lang.TypeMessage(value))
	case typecheck.Bytes:
		switch v := value.(type) {
		case []byte, asset.ContentRef:
			return nil
		case string:
			if ref, ok := asset.ParseReference(v); ok && ref.Kind == asset.ReferenceKindContent {
				return nil
			}
		case []any:
			return checkConfigValue(typecheck.TList(typecheck.TInteger()), v)
		}
		return fmt.Errorf("expected bytes, got %s", lang.TypeMessage(value))
	case typecheck.Integer:
		if _, ok := value.(int64); ok {
			return nil
		}
		return fmt.Errorf("expected integer, got %s", lang.TypeMessage(value))
	case typecheck.Number:
		switch value.(type) {
		case int64, float64:
			return nil
		}
		return fmt.Errorf("expected number, got %s", lang.TypeMessage(value))
	case typecheck.Boolean:
		if _, ok := value.(bool); ok {
			return nil
		}
		return fmt.Errorf("expected boolean, got %s", lang.TypeMessage(value))
	case typecheck.Null:
		if value == nil {
			return nil
		}
		return fmt.Errorf("expected null, got %s", lang.TypeMessage(value))
	case typecheck.List:
		items, ok := value.([]any)
		if !ok {
			return fmt.Errorf("expected list, got %s", lang.TypeMessage(value))
		}
		for i, item := range items {
			if err := checkConfigValue(elemType(t), item); err != nil {
				return diagnostic.Context(fmt.Sprintf("element %d", i), err)
			}
		}
		return nil
	case typecheck.Map:
		items, ok := value.(map[string]any)
		if !ok {
			return fmt.Errorf("expected map, got %s", lang.TypeMessage(value))
		}
		keys := slices.Sorted(maps.Keys(items))
		for _, key := range keys {
			if err := checkConfigValue(elemType(t), items[key]); err != nil {
				return diagnostic.Context(fmt.Sprintf("key %q", key), err)
			}
		}
		return nil
	case typecheck.Object, typecheck.LibraryConfig:
		obj, ok := value.(map[string]any)
		if !ok {
			return fmt.Errorf("expected object, got %s", lang.TypeMessage(value))
		}
		return checkConfigObject(t.Fields, obj, &LibrarySchema{ConfigurationOpen: t.Open})
	case typecheck.Tuple:
		items, ok := value.([]any)
		if !ok {
			return fmt.Errorf("expected tuple, got %s", lang.TypeMessage(value))
		}
		if len(items) != len(t.Elems) {
			return fmt.Errorf("expected tuple of %d elements, got %d", len(t.Elems), len(items))
		}
		for i, item := range items {
			if err := checkConfigValue(t.Elems[i], item); err != nil {
				return diagnostic.Context(fmt.Sprintf("element %d", i), err)
			}
		}
		return nil
	case typecheck.Union:
		for _, member := range t.Elems {
			if err := checkConfigValue(member, value); err == nil {
				return nil
			}
		}
		return fmt.Errorf("value does not match any union member")
	}
	return nil
}

func elemType(t typecheck.Type) typecheck.Type {
	if t.Elem == nil {
		return typecheck.TUnknown()
	}
	return *t.Elem
}

func checkConfigConstraints(
	specs []lang.ConstraintSpec, values map[string]any, assetCache *asset.Cache,
) error {
	if len(specs) == 0 {
		return nil
	}
	entries, perr := lang.ParseSpecs(specs)
	if perr.Len() > 0 {
		return perr.Err()
	}
	eval := func(expr lang.Expr, binds []lang.EachBinding) (any, error) {
		ctx := &EvalContext{Inputs: values, AssetCache: assetCache, MissingAsNull: true}
		ApplyBindings(ctx, binds)
		return Eval(expr, ctx)
	}
	errs := lang.CheckConstraintEntries(entries, values, eval, lang.DisplayRooted)
	if errs.Len() > 0 {
		return errs.Err()
	}
	return nil
}
