package runtime

import (
	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/typecheck"
)

// LibrarySchema describes a Go library's registered resource, data
// source, and action types as the dev CLI sees them at compile time.
// Each entry is keyed by the type's kebab-case name (the same name
// used in factory source).
type LibrarySchema struct {
	Resources   map[string]*TypeSchema
	DataSources map[string]*TypeSchema
	Actions     map[string]*TypeSchema
	// Functions maps each function name the library exports to its
	// declared signature. The implementations live in the compiled Go
	// and cannot run at compile time, but the signature lets the
	// reference checker reject a call to an unknown function or one
	// given the wrong number of arguments, and the inferrer check each
	// argument's type and use the result type. A function registered
	// without declared types reads as all-Unknown, which counts
	// arguments but checks no types.
	Functions map[string]typecheck.FuncSig

	// Configuration describes the fields of the library's Configuration
	// struct, keyed by kebab-case field name. Nil when the library
	// declares no configuration or when the struct behind the
	// ConfigurationType's New function cannot be read from source.
	// HasConfiguration distinguishes the two: it is true whenever the
	// library declares a configuration, readable or not, so checks can
	// tell "no configuration" from "fields unknowable".
	ConfigurationOpen               bool
	Configuration                   map[string]typecheck.Type
	ConfigurationFields             []typecheck.ObjectField
	ConfigurationDefaults           []lang.DefaultSpec
	ConfigurationConstraints        []lang.ConstraintSpec
	ConfigurationNonpersistentPaths []string
	ConfigurationIdentity           string
	ConfigurationDigest             string
	ConfigurationEmpty              bool
	HasConfiguration                bool
}

// TypeSchema describes the input and output fields of one resource,
// data source, or action. Each map keys a kebab-case field name (the
// form factory source uses) to that field's semantic Type. Inputs
// lists the receiver type's exported fields; Outputs lists the
// output struct's. The walker that builds this schema (goschema)
// recursively expands named struct types so nested object fields
// can be type-checked too.
//
// SensitiveInputs and SensitiveOutputs hold the kebab-case names of
// fields a library marked sensitive via a `ub:",sensitive"` struct
// tag. These names identify top-level fields. Selections within a
// sensitive field inherit its sensitivity.
type TypeSchema struct {
	InputsOpen       bool
	OutputsOpen      bool
	Inputs           map[string]typecheck.Type
	Outputs          map[string]typecheck.Type
	SensitiveInputs  []string
	SensitiveOutputs []string

	// EvaluatedInputs describes inputs for runtime validation in a compiled factory.
	EvaluatedInputs map[string]typecheck.Type

	// Constraints holds the type's cross-field constraints, derived from
	// its Constraints method at compile time, in the embeddable string
	// form. A check parses them with lang.ParseSpecs and runs them through
	// lang.CheckConstraintEntries, the same path UB constraints take.
	Constraints []lang.ConstraintSpec

	// Defaults holds the type's declared input defaults, derived from
	// its Defaults method at compile time. A field with a Value default
	// is filled in when a body leaves it out; an Optional marker only
	// declares that absence is fine. Any other input is required.
	Defaults []lang.DefaultSpec
}

// HasRuntimeData reports whether the compiler should emit this type's metadata.
func (s *TypeSchema) HasRuntimeData() bool {
	return s != nil &&
		(s.InputsOpen || s.OutputsOpen || s.Inputs != nil ||
			len(s.SensitiveInputs) > 0 || len(s.SensitiveOutputs) > 0)
}

// ForType returns the selected export's schema within a node category.
// It returns nil for unsupported categories or absent exports.
func (s *LibrarySchema) ForType(category Category, export string) *TypeSchema {
	switch category {
	case NodeResource:
		return s.Resources[export]
	case NodeDataSource:
		return s.DataSources[export]
	case NodeAction:
		return s.Actions[export]
	default:
		return nil
	}
}
