package runtime

import (
	"reflect"
	"slices"

	"github.com/cloudboss/unobin/pkg/encoding/ub"
	"github.com/cloudboss/unobin/pkg/libraryapi"
)

func validateOpenObjectsAPI(lib *Library) error {
	if lib == nil {
		return nil
	}
	var roots []reflect.Type
	for _, registration := range lib.Resources {
		roots = append(roots, registrationInputType(registration), registration.OutputType())
	}
	for _, registration := range lib.DataSources {
		roots = append(roots, registrationInputType(registration), registration.OutputType())
	}
	for _, registration := range lib.Actions {
		roots = append(roots, registrationInputType(registration), registration.OutputType())
	}
	if lib.Configuration != nil {
		roots = append(roots, lib.Configuration.ValueType())
	}
	seen := map[reflect.Type]bool{}
	var visit func(reflect.Type) bool
	visit = func(t reflect.Type) bool {
		if t == nil || seen[t] {
			return false
		}
		seen[t] = true
		switch t.Kind() {
		case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Array:
			return visit(t.Elem())
		case reflect.Struct:
			for f := range t.Fields() {
				tag := ub.ParseTag(f.Tag.Get("ub"))
				if tag.Remain {
					return true
				}
				if f.IsExported() && !tag.Skip && visit(f.Type) {
					return true
				}
			}
		}
		return false
	}
	for _, t := range roots {
		if err := ub.ValidateObjects(t); err != nil {
			return err
		}
	}
	if slices.ContainsFunc(roots, visit) {
		return libraryapi.RequireCapability(lib.Compatibility.RequiredAPI, "1.2", "open Go objects")
	}
	return nil
}

func registrationInputType(registration interface{ NewReceiver() any }) reflect.Type {
	if typed, ok := registration.(interface{ inputType() reflect.Type }); ok {
		return typed.inputType()
	}
	return reflect.TypeOf(registration.NewReceiver())
}
