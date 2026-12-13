package state

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cloudboss/unobin/internal/jsonvalue"
	"github.com/cloudboss/unobin/pkg/stateref"
)

const (
	// LegacyFormatVersion is the prior snapshot schema version imported via
	// compatibility decoding.
	LegacyFormatVersion = 2

	// CurrentFormatVersion is the schema version this package writes for
	// snapshots. Older versions below LegacyFormatVersion error on read.
	CurrentFormatVersion = 3
)

// Binding identifies the implementation selected for an entry or scope.
type Binding struct {
	Alias       string `json:"alias"`
	LibraryPath string `json:"library-path,omitempty"`
	Export      string `json:"kind,omitempty"`
}

// Scope describes an enclosing composite call scope stored independently from
// observation entries so surviving child resources retain their scope metadata
// even when a composite call is unsaved or removed from source.
type Scope struct {
	Address   string      `json:"address"`
	Parent    string      `json:"parent,omitempty"`
	Category  string      `json:"category"`
	Binding   *Binding    `json:"binding"`
	Arguments *Projection `json:"arguments,omitempty"`
}

// Entry describes a resource, data observation, action, or composite call.
// Category identifies the address namespace. Composite marks a call boundary
// independently of its category. Binding identifies its implementation.
//
// SensitiveInputs and SensitiveOutputs name the kebab-case fields whose
// values came from a sensitive source. Renderers mask the matching
// entries when printing.
type Entry struct {
	Address   string `json:"address"`
	Category  string `json:"category"`
	Composite bool   `json:"composite"`

	Binding          *Binding `json:"binding,omitempty"`
	SchemaVersion    int      `json:"schema-version,omitempty"`
	SensitiveInputs  []string `json:"sensitive-inputs,omitempty"`
	SensitiveOutputs []string `json:"sensitive-outputs,omitempty"`

	TriggerHash string `json:"trigger-hash,omitempty"`

	Inputs  map[string]any `json:"inputs,omitempty"`
	Outputs map[string]any `json:"outputs,omitzero"`

	// Configuration contains the durable projection of library settings reviewed
	// for this resource. Public fields identify the managed target; temporary
	// fields are marked temporary without storing their payloads.
	Configuration *Projection `json:"configuration,omitempty"`
	DependsOn     []string    `json:"depends-on,omitempty"`
}

type entryJSON struct {
	Address          string         `json:"address"`
	Category         string         `json:"category"`
	Composite        bool           `json:"composite"`
	Binding          *Binding       `json:"binding,omitempty"`
	SchemaVersion    int            `json:"schema-version,omitempty"`
	SensitiveInputs  []string       `json:"sensitive-inputs,omitempty"`
	SensitiveOutputs []string       `json:"sensitive-outputs,omitempty"`
	TriggerHash      string         `json:"trigger-hash,omitempty"`
	Inputs           map[string]any `json:"inputs,omitempty"`
	Outputs          map[string]any `json:"outputs,omitzero"`
	Configuration    *Projection    `json:"configuration,omitempty"`
	DependsOn        []string       `json:"depends-on,omitempty"`
}

func (e Entry) MarshalJSON() ([]byte, error) {
	raw := entryJSON(e)
	raw.Inputs = jsonvalue.PrepareMap(e.Inputs)
	raw.Outputs = jsonvalue.PrepareMap(e.Outputs)
	return json.Marshal(raw)
}

func (e *Entry) UnmarshalJSON(b []byte) error {
	var raw struct {
		entryJSON
		Composite *bool `json:"composite"`
	}
	decoder := json.NewDecoder(bytes.NewReader(b))
	decoder.UseNumber()
	if err := decoder.Decode(&raw); err != nil {
		return err
	}
	if raw.Composite == nil {
		return fmt.Errorf("entry %q missing composite", raw.Address)
	}
	raw.entryJSON.Composite = *raw.Composite
	jsonvalue.CoerceNumbers(raw.Inputs)
	jsonvalue.CoerceNumbers(raw.Outputs)
	*e = Entry(raw.entryJSON)
	return nil
}

// FactoryInfo identifies the stack a snapshot belongs to. ContentRevision
// is the content-addressable hash the binary was compiled with.
type FactoryInfo struct {
	Name            string `json:"name"`
	Version         string `json:"version"`
	ContentRevision string `json:"content-revision"`
}

// Snapshot is the in-memory contents of one state file. The runtime reads
// the current snapshot at the start of plan or apply, and writes a fresh
// one after each successful resource action.
type Snapshot struct {
	FormatVersion    int            `json:"format-version"`
	Factory          FactoryInfo    `json:"factory"`
	Stack            string         `json:"stack"`
	GeneratedAt      time.Time      `json:"generated-at"`
	Scopes           []*Scope       `json:"scopes,omitempty"`
	Entries          []*Entry       `json:"entries"`
	Outputs          map[string]any `json:"outputs,omitempty"`
	SensitiveOutputs []string       `json:"sensitive-outputs,omitempty"`

	ImportedFormatVersion int `json:"-"`
}

type snapshotJSON Snapshot

func (s Snapshot) MarshalJSON() ([]byte, error) {
	raw := snapshotJSON(s)
	raw.Outputs = jsonvalue.PrepareMap(s.Outputs)
	return json.Marshal(raw)
}

// NewSnapshot returns an empty snapshot at the current schema version.
func NewSnapshot(factory FactoryInfo, stack string) *Snapshot {
	return &Snapshot{
		FormatVersion: CurrentFormatVersion,
		Factory:       factory,
		Stack:         stack,
		GeneratedAt:   time.Now().UTC(),
		Entries:       nil,
	}
}

// Find returns the entry at address, or nil.
func (s *Snapshot) Find(address string) *Entry {
	for _, e := range s.Entries {
		if e != nil && e.Address == address {
			return e
		}
	}
	return nil
}

func scopeAddress(sc *Scope) string {
	if sc == nil {
		return ""
	}
	return sc.Address
}

func compareScopes(a, b *Scope) int {
	return cmp.Compare(scopeAddress(a), scopeAddress(b))
}

func compareScopeAddress(sc *Scope, address string) int {
	return cmp.Compare(scopeAddress(sc), address)
}

// FindScope returns the scope at address, or nil.
func (s *Snapshot) FindScope(address string) *Scope {
	if s == nil || len(s.Scopes) == 0 {
		return nil
	}
	if idx, found := slices.BinarySearchFunc(s.Scopes, address, compareScopeAddress); found {
		if sc := s.Scopes[idx]; sc != nil && sc.Address == address {
			return sc
		}
	}
	return nil
}

// UpsertScope replaces an existing scope with the same address or inserts a
// new scope, keeping scopes sorted by address.
func (s *Snapshot) UpsertScope(scope *Scope) {
	if scope == nil {
		return
	}
	n := len(s.Scopes)
	if n == 0 || scopeAddress(s.Scopes[n-1]) < scope.Address {
		s.Scopes = append(s.Scopes, scope)
		return
	}
	idx, found := slices.BinarySearchFunc(s.Scopes, scope.Address, compareScopeAddress)
	if found {
		s.Scopes[idx] = scope
		return
	}
	s.Scopes = slices.Insert(s.Scopes, idx, scope)
}

// EncodeSnapshot serializes s as pretty-printed format-3 JSON with a trailing
// newline. Map keys are sorted by encoding/json so two encodes of the same
// snapshot produce identical bytes.
func EncodeSnapshot(s *Snapshot) ([]byte, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("snapshot: %w", err)
	}
	if err := jsonvalue.CheckStored(b); err != nil {
		return nil, fmt.Errorf("snapshot: %w", err)
	}
	return append(b, '\n'), nil
}

// DecodeSnapshot parses a format-3 JSON snapshot or imports a format-2
// snapshot through the legacy adapter, restoring integer values as int64.
func DecodeSnapshot(b []byte) (*Snapshot, error) {
	if err := jsonvalue.CheckStored(b); err != nil {
		return nil, fmt.Errorf("snapshot: %w", err)
	}
	var header struct {
		FormatVersion int `json:"format-version"`
	}
	if err := json.Unmarshal(b, &header); err != nil {
		return nil, fmt.Errorf("snapshot: %w", err)
	}
	switch header.FormatVersion {
	case CurrentFormatVersion:
		return decodeSnapshotV3(b)
	case LegacyFormatVersion:
		return decodeLegacyV2Snapshot(b)
	default:
		return nil, fmt.Errorf(
			"snapshot: unsupported format-version %d (this build expects %d); recreate the state",
			header.FormatVersion,
			CurrentFormatVersion,
		)
	}
}

func decodeSnapshotV3(b []byte) (*Snapshot, error) {
	var s Snapshot
	decoder := json.NewDecoder(bytes.NewReader(b))
	decoder.UseNumber()
	if err := decoder.Decode(&s); err != nil {
		return nil, fmt.Errorf("snapshot: %w", err)
	}
	jsonvalue.CoerceNumbers(s.Outputs)
	if err := s.Validate(); err != nil {
		return nil, err
	}
	if !slices.IsSortedFunc(s.Scopes, compareScopes) {
		slices.SortFunc(s.Scopes, compareScopes)
	}
	return &s, nil
}

type legacyV2Entry struct {
	Address          string         `json:"address"`
	Category         string         `json:"category"`
	Composite        *bool          `json:"composite"`
	Binding          *Binding       `json:"binding,omitempty"`
	SchemaVersion    int            `json:"schema-version,omitempty"`
	SensitiveInputs  []string       `json:"sensitive-inputs,omitempty"`
	SensitiveOutputs []string       `json:"sensitive-outputs,omitempty"`
	TriggerHash      string         `json:"trigger-hash,omitempty"`
	Inputs           map[string]any `json:"inputs,omitempty"`
	Outputs          map[string]any `json:"outputs,omitempty"`
	Configuration    map[string]any `json:"configuration,omitempty"`
	DependsOn        []string       `json:"depends-on,omitempty"`
}

type legacyV2Snapshot struct {
	FormatVersion int              `json:"format-version"`
	Factory       FactoryInfo      `json:"factory"`
	Stack         string           `json:"stack"`
	GeneratedAt   time.Time        `json:"generated-at"`
	Entries       []*legacyV2Entry `json:"entries"`
	Outputs       map[string]any   `json:"outputs,omitempty"`
}

func decodeLegacyV2Snapshot(b []byte) (*Snapshot, error) {
	var legacy legacyV2Snapshot
	decoder := json.NewDecoder(bytes.NewReader(b))
	decoder.UseNumber()
	if err := decoder.Decode(&legacy); err != nil {
		return nil, fmt.Errorf("snapshot: %w", err)
	}
	jsonvalue.CoerceNumbers(legacy.Outputs)
	snap := &Snapshot{
		FormatVersion:         CurrentFormatVersion,
		ImportedFormatVersion: LegacyFormatVersion,
		Factory:               legacy.Factory,
		Stack:                 legacy.Stack,
		GeneratedAt:           legacy.GeneratedAt,
		Outputs:               legacy.Outputs,
	}
	if legacy.Entries != nil {
		snap.Entries = make([]*Entry, 0, len(legacy.Entries))
	}
	for i, raw := range legacy.Entries {
		if raw == nil {
			return nil, fmt.Errorf("snapshot: entries[%d] is nil", i)
		}
		if raw.Composite == nil {
			return nil, fmt.Errorf("snapshot: entry %q missing composite", raw.Address)
		}
		jsonvalue.CoerceNumbers(raw.Inputs)
		jsonvalue.CoerceNumbers(raw.Outputs)
		jsonvalue.CoerceNumbers(raw.Configuration)
		cfgProj, err := ProjectPublicMap(raw.Configuration)
		if err != nil {
			return nil, fmt.Errorf("snapshot: entry %q configuration: %w", raw.Address, err)
		}
		ent := &Entry{
			Address:          raw.Address,
			Category:         raw.Category,
			Composite:        *raw.Composite,
			Binding:          raw.Binding,
			SchemaVersion:    raw.SchemaVersion,
			SensitiveInputs:  raw.SensitiveInputs,
			SensitiveOutputs: raw.SensitiveOutputs,
			TriggerHash:      raw.TriggerHash,
			Inputs:           raw.Inputs,
			Outputs:          raw.Outputs,
			Configuration:    cfgProj,
			DependsOn:        raw.DependsOn,
		}
		snap.Entries = append(snap.Entries, ent)
		if ent.Composite {
			argsProj, err := ProjectPublicMap(ent.Inputs)
			if err != nil {
				return nil, fmt.Errorf("snapshot: scope %q arguments: %w", ent.Address, err)
			}
			var bindingCopy *Binding
			if ent.Binding != nil {
				copyVal := *ent.Binding
				bindingCopy = &copyVal
			}
			snap.UpsertScope(&Scope{
				Address:   ent.Address,
				Parent:    parentAddress(ent.Address),
				Category:  ent.Category,
				Binding:   bindingCopy,
				Arguments: argsProj,
			})
		}
	}
	if err := snap.Validate(); err != nil {
		return nil, err
	}
	return snap, nil
}

// Validate checks format version, scope catalog closure, entry categories,
// required bindings, durable configuration projections, and duplicate addresses.
func (s *Snapshot) Validate() error {
	if s.FormatVersion != CurrentFormatVersion {
		return fmt.Errorf("snapshot: format-version is %d, expected %d",
			s.FormatVersion, CurrentFormatVersion)
	}
	scopeSet := make(map[string]*Scope, len(s.Scopes))
	for i, sc := range s.Scopes {
		if sc == nil {
			return fmt.Errorf("snapshot: scopes[%d] is nil", i)
		}
		if sc.Address == "" {
			return fmt.Errorf("snapshot: scopes[%d] missing address", i)
		}
		if _, dup := scopeSet[sc.Address]; dup {
			return fmt.Errorf("snapshot: duplicate scope %q", sc.Address)
		}
		if err := sc.validate(); err != nil {
			return err
		}
		scopeSet[sc.Address] = sc
	}
	for _, sc := range s.Scopes {
		if sc.Parent != "" && scopeSet[sc.Parent] == nil {
			return fmt.Errorf("snapshot: scope %q missing parent scope %q", sc.Address, sc.Parent)
		}
	}
	entrySet := make(map[string]*Entry, len(s.Entries))
	for i, e := range s.Entries {
		if e == nil {
			return fmt.Errorf("snapshot: entries[%d] is nil", i)
		}
		if e.Address == "" {
			return fmt.Errorf("snapshot: entries[%d] missing address", i)
		}
		if _, dup := entrySet[e.Address]; dup {
			return fmt.Errorf("snapshot: duplicate address %q", e.Address)
		}
		if err := e.validate(); err != nil {
			return err
		}
		entrySet[e.Address] = e
	}
	for _, e := range s.Entries {
		parent := parentAddress(e.Address)
		if parent == "" {
			continue
		}
		if scopeSet[parent] != nil {
			continue
		}
		parentEntry := entrySet[parent]
		if parentEntry != nil && parentEntry.Composite {
			continue
		}
		return fmt.Errorf("snapshot: entry %q missing enclosing scope %q", e.Address, parent)
	}
	return nil
}

func (sc *Scope) validate() error {
	if err := validateCategory("scope", sc.Address, sc.Category); err != nil {
		return err
	}
	if err := validateBinding("scope", sc.Address, sc.Binding); err != nil {
		return err
	}
	if expected := parentAddress(sc.Address); sc.Parent != expected {
		return fmt.Errorf("snapshot: scope %q parent is %q, expected %q",
			sc.Address, sc.Parent, expected)
	}
	if sc.Arguments != nil {
		if err := sc.Arguments.Validate(); err != nil {
			return fmt.Errorf("snapshot: scope %q arguments: %w", sc.Address, err)
		}
		if sc.Arguments.Kind != ProjectionObject {
			return fmt.Errorf("snapshot: scope %q arguments must be an object projection",
				sc.Address)
		}
		if sc.Arguments.ContainsPending() {
			return fmt.Errorf("snapshot: scope %q arguments cannot contain pending values",
				sc.Address)
		}
	}
	return nil
}

func (e *Entry) validate() error {
	if err := validateCategory("entry", e.Address, e.Category); err != nil {
		return err
	}
	if err := validateBinding("entry", e.Address, e.Binding); err != nil {
		return err
	}
	if e.Configuration != nil {
		if err := e.Configuration.Validate(); err != nil {
			return fmt.Errorf("snapshot: entry %q configuration: %w", e.Address, err)
		}
		if e.Configuration.Kind != ProjectionObject {
			return fmt.Errorf("snapshot: entry %q configuration must be an object projection",
				e.Address)
		}
		if e.Configuration.ContainsPending() {
			return fmt.Errorf("snapshot: entry %q configuration cannot contain pending values",
				e.Address)
		}
	}
	for _, dep := range e.DependsOn {
		if dep == "" {
			return fmt.Errorf("snapshot: entry %q has empty dependency", e.Address)
		}
		if dep == e.Address {
			return fmt.Errorf("snapshot: entry %q cannot depend on itself", e.Address)
		}
	}
	return nil
}

func validateCategory(kind, address, category string) error {
	if category == "" {
		return fmt.Errorf("snapshot: %s %q missing category", kind, address)
	}
	switch category {
	case "resource", "data-source", "action":
		return nil
	default:
		return fmt.Errorf("snapshot: %s %q has category %q", kind, address, category)
	}
}

func validateBinding(kind, address string, binding *Binding) error {
	if binding == nil {
		return fmt.Errorf("snapshot: %s %q binding missing", kind, address)
	}
	if binding.Alias == "" {
		return fmt.Errorf("snapshot: %s %q binding missing alias", kind, address)
	}
	if binding.Export == "" {
		return fmt.Errorf("snapshot: %s %q binding missing kind", kind, address)
	}
	return nil
}

func parentAddress(address string) string {
	if parent, err := stateref.Parent(address); err == nil {
		return parent
	}
	if i := strings.LastIndex(address, "/"); i >= 0 {
		return address[:i]
	}
	return ""
}
