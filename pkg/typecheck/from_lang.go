package typecheck

import (
	"github.com/cloudboss/unobin/pkg/lang"
)

// FromLang turns a parsed lang.TypeExpr into a semantic Type.
// Returns TUnknown when the input is nil or names a constructor the
// converter does not understand; the checker treats Unknown as a
// silent skip.
func FromLang(t lang.TypeExpr) Type {
	return FromLangWith(t, nil)
}

// FromLangWith converts t using resolveLibraryConfig for any
// library-config type expression, including nested ones.
func FromLangWith(
	t lang.TypeExpr,
	resolveLibraryConfig func(*lang.TypeLibraryConfig) Type,
) Type {
	switch v := t.(type) {
	case nil:
		return TUnknown()
	case *lang.TypeAtomic:
		return atomicFromLang(v.Name)
	case *lang.TypeList:
		return TList(FromLangWith(v.Elem, resolveLibraryConfig))
	case *lang.TypeMap:
		return TMap(FromLangWith(v.Elem, resolveLibraryConfig))
	case *lang.TypeTuple:
		elems := make([]Type, len(v.Elements))
		for i, e := range v.Elements {
			elems[i] = FromLangWith(e, resolveLibraryConfig)
		}
		return TTuple(elems)
	case *lang.TypeObject:
		fields := make([]ObjectField, 0, len(v.Fields))
		for _, f := range v.Fields {
			fields = append(fields, objectFieldFromLang(f, resolveLibraryConfig))
		}
		if v.Open {
			return TOpenObject(fields)
		}
		return TObject(fields)
	case *lang.TypeOptional:
		return TOptional(FromLangWith(v.Elem, resolveLibraryConfig))
	case *lang.TypeLibraryConfig:
		if resolveLibraryConfig != nil {
			return resolveLibraryConfig(v)
		}
		return TUnknown()
	}
	return TUnknown()
}

func atomicFromLang(name string) Type {
	switch name {
	case "string":
		return TString()
	case "integer":
		return TInteger()
	case "number":
		return TNumber()
	case "boolean":
		return TBoolean()
	case "null":
		return TNull()
	case "opaque":
		return TOpaque()
	}
	return TUnknown()
}

// objectFieldFromLang converts a TypeObjectField, which may use
// either a bare type or a full input declaration. An input
// declaration is unwrapped through typeFromInputDecl below; nullable
// optional() fields set Optional, and non-null defaults set Defaulted.
func objectFieldFromLang(
	f *lang.TypeObjectField,
	resolveLibraryConfig func(*lang.TypeLibraryConfig) Type,
) ObjectField {
	var inner lang.TypeExpr
	var optional, defaulted bool
	if f.Type != nil {
		inner, optional, defaulted = peelOptional(f.Type)
	} else if f.Decl != nil {
		inner, optional, defaulted = typeFromInputDecl(f.Decl)
	}
	if inner == nil {
		return ObjectField{Name: f.Name, Type: TUnknown(), Optional: optional, Defaulted: defaulted}
	}
	return ObjectField{
		Name:      f.Name,
		Type:      FromLangWith(inner, resolveLibraryConfig),
		Optional:  optional,
		Defaulted: defaulted,
	}
}

func peelOptional(t lang.TypeExpr) (lang.TypeExpr, bool, bool) {
	if opt, ok := t.(*lang.TypeOptional); ok {
		return opt.Elem, true, false
	}
	return t, false, false
}

// typeFromInputDecl walks an input declaration object literal (the
// `{ type: ...  description: ...  ... }` form) and pulls out the
// parsed `type:` field. The booleans report whether the field may be
// omitted and whether omission fills a non-null default.
func typeFromInputDecl(decl *lang.ObjectLit) (lang.TypeExpr, bool, bool) {
	if decl == nil {
		return nil, false, false
	}
	for _, fld := range decl.Fields {
		if fld.Key.Kind != lang.FieldIdent || fld.Key.Name != "type" {
			continue
		}
		t, ok := fld.Value.(lang.TypeExpr)
		if !ok {
			return nil, false, false
		}
		if opt, ok := t.(*lang.TypeOptional); ok {
			return opt.Elem, true, false
		}
		if hasInputDefault(decl) {
			return t, true, true
		}
		return t, false, false
	}
	return nil, false, false
}

func hasInputDefault(decl *lang.ObjectLit) bool {
	for _, fld := range decl.Fields {
		if fld.Key.Kind == lang.FieldIdent && fld.Key.Name == "default" {
			return true
		}
	}
	return false
}

// InputsFromBlock walks an `inputs:` block object literal and
// returns each input's name to its semantic type. A nullable optional()
// input sets Optional, and a non-null default sets Defaulted.
func InputsFromBlock(decl *lang.ObjectLit) []ObjectField {
	if decl == nil {
		return nil
	}
	var fields []ObjectField
	for _, fld := range decl.Fields {
		if fld.Key.Kind != lang.FieldIdent || fld.Key.IsMeta() {
			continue
		}
		obj, ok := fld.Value.(*lang.ObjectLit)
		if !ok {
			continue
		}
		inner, optional, defaulted := typeFromInputDecl(obj)
		var t Type
		if inner == nil {
			t = TUnknown()
		} else {
			t = FromLang(inner)
		}
		fields = append(fields, ObjectField{
			Name:      fld.Key.Name,
			Type:      t,
			Optional:  optional,
			Defaulted: defaulted,
		})
	}
	return fields
}
