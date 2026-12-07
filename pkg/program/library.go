package program

import (
	"maps"
	"slices"

	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
	"github.com/cloudboss/unobin/pkg/resolve"
	"github.com/cloudboss/unobin/pkg/runtime"
)

// RuntimeTypeSchemas retains schema fields needed for the types used by a factory.
func RuntimeTypeSchemas(
	types map[string]*runtime.TypeSchema, used map[string]bool, category runtime.Category,
) map[string]*runtime.TypeSchema {
	out := make(map[string]*runtime.TypeSchema)
	for name, schema := range types {
		if !used[string(category)+"."+name] || !schema.HasRuntimeData() {
			continue
		}
		out[name] = &runtime.TypeSchema{
			InputsOpen:       schema.InputsOpen,
			OutputsOpen:      schema.OutputsOpen,
			Inputs:           maps.Clone(schema.Inputs),
			SensitiveInputs:  slices.Clone(schema.SensitiveInputs),
			SensitiveOutputs: slices.Clone(schema.SensitiveOutputs),
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

type LibrarySpec struct {
	Constraints map[string][]lang.ConstraintSpec
	Defaults    map[string][]lang.DefaultSpec
	Schema      *runtime.LibrarySchema
}

func (s LibrarySpec) Empty() bool {
	if len(s.Constraints) > 0 || len(s.Defaults) > 0 {
		return false
	}
	schema := s.Schema
	if schema == nil {
		return true
	}
	if schema.HasConfiguration || schema.Configuration != nil ||
		len(schema.ConfigurationNonpersistentPaths) > 0 ||
		len(schema.ConfigurationFields) > 0 || len(schema.ConfigurationDefaults) > 0 ||
		len(schema.ConfigurationConstraints) > 0 || schema.ConfigurationIdentity != "" ||
		schema.ConfigurationDigest != "" || schema.ConfigurationOpen ||
		schema.ConfigurationEmpty {
		return false
	}
	for _, types := range []map[string]*runtime.TypeSchema{
		schema.Resources, schema.DataSources, schema.Actions,
	} {
		for _, typ := range types {
			if typ.HasRuntimeData() {
				return false
			}
		}
	}
	return true
}

// ConstraintsFromSchema flattens a Go library's per-type constraints into a map
// keyed by "<kind>.<type>".
func ConstraintsFromSchema(schema *runtime.LibrarySchema) map[string][]lang.ConstraintSpec {
	return typeSpecsFromSchema(schema, func(ts *runtime.TypeSchema) []lang.ConstraintSpec {
		return ts.Constraints
	})
}

// DefaultsFromSchema flattens a Go library's per-type defaults into a map
// keyed by "<kind>.<type>".
func DefaultsFromSchema(schema *runtime.LibrarySchema) map[string][]lang.DefaultSpec {
	return typeSpecsFromSchema(schema, func(ts *runtime.TypeSchema) []lang.DefaultSpec {
		return ts.Defaults
	})
}

func typeSpecsFromSchema[T any](
	schema *runtime.LibrarySchema,
	pick func(*runtime.TypeSchema) []T,
) map[string][]T {
	if schema == nil {
		return nil
	}
	out := map[string][]T{}
	add := func(kind runtime.NodeKind, types map[string]*runtime.TypeSchema) {
		for typ, ts := range types {
			if specs := pick(ts); len(specs) > 0 {
				out[string(kind)+"."+typ] = specs
			}
		}
	}
	add(runtime.NodeResource, schema.Resources)
	add(runtime.NodeDataSource, schema.DataSources)
	add(runtime.NodeAction, schema.Actions)
	if len(out) == 0 {
		return nil
	}
	return out
}

// UsedSyntaxLibraryTypes returns the "<kind>.<type>" keys referenced per import alias in body.
func UsedSyntaxLibraryTypes(body syntax.FactoryBody) map[string]map[string]bool {
	used := map[string]map[string]bool{}
	add := func(kind string, decls []syntax.NodeDecl) {
		for _, decl := range decls {
			alias := decl.Selector.Alias.Name
			if used[alias] == nil {
				used[alias] = map[string]bool{}
			}
			used[alias][kind+"."+decl.Selector.Export.Name] = true
		}
	}
	add("resource", body.Resources)
	add(string(runtime.NodeDataSource), body.Data)
	add("action", body.Actions)
	return used
}

// KeepUsedTypes returns entries of m whose "<kind>.<type>" key is in used, or nil if empty.
func KeepUsedTypes[T any](m map[string][]T, used map[string]bool) map[string][]T {
	out := map[string][]T{}
	for key, specs := range m {
		if used[key] {
			out[key] = specs
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// KeepUsedSchema returns a copy of schema containing only used runtime types and configuration.
func KeepUsedSchema(
	schema *runtime.LibrarySchema,
	used map[string]bool,
) *runtime.LibrarySchema {
	if schema == nil {
		return nil
	}
	out := &runtime.LibrarySchema{
		Resources:   RuntimeTypeSchemas(schema.Resources, used, runtime.NodeResource),
		DataSources: RuntimeTypeSchemas(schema.DataSources, used, runtime.NodeDataSource),
		Actions:     RuntimeTypeSchemas(schema.Actions, used, runtime.NodeAction),
	}
	CopyConfigurationSchema(out, schema)
	if len(out.Resources)+len(out.DataSources)+len(out.Actions) == 0 &&
		!out.HasConfiguration {
		return nil
	}
	return out
}

// CopyConfigurationSchema copies configuration metadata from src onto dst when present.
func CopyConfigurationSchema(dst, src *runtime.LibrarySchema) {
	if src == nil || !src.HasConfiguration {
		return
	}
	dst.HasConfiguration = src.HasConfiguration
	dst.Configuration = maps.Clone(src.Configuration)
	dst.ConfigurationFields = slices.Clone(src.ConfigurationFields)
	dst.ConfigurationDefaults = slices.Clone(src.ConfigurationDefaults)
	dst.ConfigurationConstraints = slices.Clone(src.ConfigurationConstraints)
	dst.ConfigurationNonpersistentPaths = slices.Clone(src.ConfigurationNonpersistentPaths)
	dst.ConfigurationIdentity = src.ConfigurationIdentity
	dst.ConfigurationDigest = src.ConfigurationDigest
	dst.ConfigurationOpen = src.ConfigurationOpen
	dst.ConfigurationEmpty = src.ConfigurationEmpty
}

type Composite struct {
	Category             string
	Export               string
	Body                 syntax.FactoryBody
	Imports              []resolve.Resolution
	Libraries            map[string]*runtime.Library
	LibraryConfigSchemas map[string]runtime.LibraryConfigSchema
	AssetSetID           string
}

type Library struct {
	Name         string
	CanonicalKey string
	Composites   []Composite
	Specs        map[string]LibrarySpec
	SourceFiles  map[string]syntax.SourceFileSpec
}
