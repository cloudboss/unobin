package runtime

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/cloudboss/unobin/internal/jsonvalue"
	"github.com/cloudboss/unobin/pkg/diagnostic"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

const (
	// LegacyPlanFormatVersion is the prior plan schema version imported via
	// compatibility decoding.
	LegacyPlanFormatVersion = 2

	// PlanFormatVersion is the schema version this package writes for plan files.
	PlanFormatVersion = 3
)

// PlanFile is the on-disk form of a plan. Steps in the file mirror the
// in-memory Plan.Steps. Inputs holds the validated root inputs the plan was
// computed against, so apply can seed them into its eval scope without reading
// the stack file again.
type PlanFile struct {
	FormatVersion int            `json:"format-version"`
	Factory       FactoryRef     `json:"factory"`
	Stack         string         `json:"stack"`
	StateRev      string         `json:"state-rev"`
	GeneratedAt   time.Time      `json:"generated-at"`
	Inputs        map[string]any `json:"inputs,omitempty"`

	Backend     *StateRef          `json:"backend,omitempty"`
	Parallelism int                `json:"parallelism,omitempty"`
	Destroy     bool               `json:"destroy,omitempty"`
	StateMoves  []PlannedEntryMove `json:"state-moves,omitempty"`
	Steps       []PlanStep         `json:"steps"`

	ImportedFormatVersion int `json:"-"`
}

type planFileJSON PlanFile

func (pf PlanFile) MarshalJSON() ([]byte, error) {
	raw := planFileJSON(pf)
	raw.Inputs = jsonvalue.PrepareMap(pf.Inputs)
	return json.Marshal(raw)
}

type planStepJSON PlanStep

func (s PlanStep) MarshalJSON() ([]byte, error) {
	raw := planStepJSON(s)
	raw.Inputs = jsonvalue.PrepareMap(s.Inputs)
	raw.PriorInputs = jsonvalue.PrepareMap(s.PriorInputs)
	raw.PriorOutputs = jsonvalue.PrepareMap(s.PriorOutputs)
	raw.ObservedOutputs = jsonvalue.PrepareMap(s.ObservedOutputs)
	return json.Marshal(raw)
}

// FactoryRef identifies the stack a plan was computed against.
type FactoryRef struct {
	Name            string `json:"name"`
	Version         string `json:"version"`
	ContentRevision string `json:"content-revision"`
}

func (pf *PlanFile) validateResourceSteps(prior *state.Snapshot) error {
	steps := make([]*PlanStep, len(pf.Steps))
	for i := range pf.Steps {
		steps[i] = &pf.Steps[i]
	}
	return validateResourceSteps(steps, prior)
}

func validateResourceSteps(planSteps []*PlanStep, prior *state.Snapshot) error {
	steps := make(map[string]*PlanStep, len(planSteps))
	destroying := map[string]bool{}
	for _, step := range planSteps {
		if err := validatePlanStepProjections(step); err != nil {
			return err
		}
		if steps[step.Address] != nil {
			return fmt.Errorf("duplicate plan step for %q", step.Address)
		}
		steps[step.Address] = step
		if step.Decision == DecisionDestroy {
			destroying[step.Address] = true
		}
	}
	if prior == nil {
		prior = &state.Snapshot{}
	}
	order := deletionOrder(prior, destroying)
	for _, entry := range prior.Entries {
		if entry.Composite || entry.Category != string(NodeResource) {
			continue
		}
		step := steps[entry.Address]
		if step == nil || step.Kind != NodeResource || step.Composite || step.Nonpersistent {
			return fmt.Errorf("missing resource step for %q", entry.Address)
		}
		if !slices.Equal(step.DependsOn, order[step.Address]) {
			return fmt.Errorf("%s has incomplete deletion order; plan again", entry.Address)
		}
		binding := entry.Binding
		if step.Decision == DecisionDestroy {
			if !sameBinding(step.Binding, binding) {
				return fmt.Errorf("%s destroy binding differs from state; plan again", entry.Address)
			}
			delete(destroying, step.Address)
		}
		if step.PriorBinding != nil && !sameBinding(step.PriorBinding, binding) {
			return fmt.Errorf("%s prior binding differs from state; plan again", entry.Address)
		}
		if step.DeferredConfig != "" {
			if step.Decision == DecisionCreate {
				return fmt.Errorf("%s requires a read before creation; plan again", entry.Address)
			}
			if !sameBinding(step.Binding, binding) && step.PriorBinding == nil {
				return fmt.Errorf("%s missing prior binding; plan again", entry.Address)
			}
		}
	}
	if len(destroying) != 0 {
		for _, step := range planSteps {
			if destroying[step.Address] && step.Kind == NodeResource && !step.Composite {
				return fmt.Errorf("cannot destroy %s without a matching state entry; plan again",
					step.Address)
			}
		}
	}
	return nil
}

// EncodePlan renders a plan as format-3 JSON bytes for on-disk storage.
func EncodePlan(p *Plan) ([]byte, error) {
	steps := make([]PlanStep, len(p.Steps))
	for i, s := range p.Steps {
		if err := validatePlanStepProjections(s); err != nil {
			return nil, diagnostic.Context("plan", err)
		}
		steps[i] = *s
	}
	pf := PlanFile{
		FormatVersion: PlanFormatVersion,
		Factory: FactoryRef{
			Name:            p.Factory.Name,
			Version:         p.Factory.Version,
			ContentRevision: p.Factory.ContentRevision,
		},
		Stack:       p.Stack,
		StateRev:    p.StateRev,
		GeneratedAt: time.Now().UTC(),
		Inputs:      p.Inputs,
		Backend:     p.Backend,
		Parallelism: p.Parallelism,
		Destroy:     p.Destroy,
		StateMoves:  p.StateMoves,
		Steps:       steps,
	}
	b, err := json.MarshalIndent(pf, "", "  ")
	if err != nil {
		return nil, diagnostic.Context("plan", err)
	}
	if err := jsonvalue.CheckStored(b); err != nil {
		return nil, diagnostic.Context("plan", err)
	}
	return append(b, '\n'), nil
}

// DecodePlan parses a format-3 plan file or imports a format-2 plan file from
// JSON bytes. It restores integer tokens as int64 when they fit, and negative
// zero, decimals, and exponents as float64.
func DecodePlan(b []byte) (*PlanFile, error) {
	if err := jsonvalue.CheckStored(b); err != nil {
		return nil, diagnostic.Context("plan", err)
	}
	var header struct {
		FormatVersion int `json:"format-version"`
	}
	if err := json.Unmarshal(b, &header); err != nil {
		return nil, diagnostic.Context("plan", err)
	}
	switch header.FormatVersion {
	case PlanFormatVersion:
		return decodePlanV3(b)
	case LegacyPlanFormatVersion:
		return decodeLegacyV2Plan(b)
	default:
		return nil, fmt.Errorf(
			"plan: unsupported format-version %d (this build expects %d); recreate the plan",
			header.FormatVersion,
			PlanFormatVersion,
		)
	}
}

func decodePlanV3(b []byte) (*PlanFile, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var pf PlanFile
	if err := dec.Decode(&pf); err != nil {
		return nil, diagnostic.Context("plan", err)
	}
	coercePlanFileNumbers(&pf)
	for i := range pf.Steps {
		if err := validatePlanStepProjections(&pf.Steps[i]); err != nil {
			return nil, diagnostic.Context("plan", err)
		}
	}
	return &pf, nil
}

type legacyV2PlanStep struct {
	Address                   string              `json:"address"`
	Kind                      Category            `json:"node-kind"`
	Binding                   *state.Binding      `json:"binding,omitempty"`
	Composite                 bool                `json:"composite,omitempty"`
	Decision                  Decision            `json:"decision"`
	Inputs                    map[string]any      `json:"inputs,omitempty"`
	Configuration             map[string]any      `json:"configuration,omitempty"`
	UnresolvedInputs          map[string][]string `json:"unresolved-inputs,omitempty"`
	DeferredConfig            string              `json:"deferred-config,omitempty"`
	PriorInputs               map[string]any      `json:"prior-inputs,omitempty"`
	PriorConfiguration        map[string]any      `json:"prior-configuration,omitempty"`
	PriorBinding              *state.Binding      `json:"prior-binding,omitempty"`
	PriorOutputs              map[string]any      `json:"prior-outputs,omitempty"`
	ObservedOutputs           map[string]any      `json:"observed-outputs,omitempty"`
	TriggerHash               string              `json:"trigger-hash,omitempty"`
	ReplacementReasons        []string            `json:"replacement-reasons,omitempty"`
	AllowedDecisions          []Decision          `json:"allowed-decisions,omitempty"`
	PendingReplacementReasons []string            `json:"pending-replacement-reasons,omitempty"`
	ExpectedStableID          *string             `json:"expected-stable-id,omitempty"`
	DependsOn                 []string            `json:"depends-on,omitempty"`
	AlreadyGone               bool                `json:"already-gone,omitempty"`
	SensitiveInputs           []string            `json:"sensitive-inputs,omitempty"`
	SensitiveOutputs          []string            `json:"sensitive-outputs,omitempty"`
}

type legacyV2PlanFile struct {
	FormatVersion int                `json:"format-version"`
	Factory       FactoryRef         `json:"factory"`
	Stack         string             `json:"stack"`
	StateRev      string             `json:"state-rev"`
	GeneratedAt   time.Time          `json:"generated-at"`
	Inputs        map[string]any     `json:"inputs,omitempty"`
	Backend       *StateRef          `json:"backend,omitempty"`
	Parallelism   int                `json:"parallelism,omitempty"`
	Destroy       bool               `json:"destroy,omitempty"`
	StateMoves    []PlannedEntryMove `json:"state-moves,omitempty"`
	Steps         []legacyV2PlanStep `json:"steps"`
}

func decodeLegacyV2Plan(b []byte) (*PlanFile, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var legacy legacyV2PlanFile
	if err := dec.Decode(&legacy); err != nil {
		return nil, diagnostic.Context("plan", err)
	}
	pf := PlanFile{
		FormatVersion:         PlanFormatVersion,
		ImportedFormatVersion: LegacyPlanFormatVersion,
		Factory:               legacy.Factory,
		Stack:                 legacy.Stack,
		StateRev:              legacy.StateRev,
		GeneratedAt:           legacy.GeneratedAt,
		Inputs:                legacy.Inputs,
		Backend:               legacy.Backend,
		Parallelism:           legacy.Parallelism,
		Destroy:               legacy.Destroy,
		StateMoves:            legacy.StateMoves,
		Steps:                 make([]PlanStep, len(legacy.Steps)),
	}
	for i, raw := range legacy.Steps {
		jsonvalue.CoerceNumbers(raw.Configuration)
		jsonvalue.CoerceNumbers(raw.PriorConfiguration)
		cfgProj, err := state.ProjectPublicMap(raw.Configuration)
		if err != nil {
			return nil, diagnostic.Context(fmt.Sprintf("plan: %s configuration", raw.Address), err)
		}
		priorCfgProj, err := state.ProjectPublicMap(raw.PriorConfiguration)
		if err != nil {
			return nil, diagnostic.Context(
				fmt.Sprintf("plan: %s prior-configuration", raw.Address), err,
			)
		}
		pf.Steps[i] = PlanStep{
			Address:                   raw.Address,
			Kind:                      raw.Kind,
			Binding:                   raw.Binding,
			Composite:                 raw.Composite,
			Decision:                  raw.Decision,
			Inputs:                    raw.Inputs,
			Configuration:             cfgProj,
			UnresolvedInputs:          raw.UnresolvedInputs,
			DeferredConfig:            raw.DeferredConfig,
			PriorInputs:               raw.PriorInputs,
			PriorConfiguration:        priorCfgProj,
			PriorBinding:              raw.PriorBinding,
			PriorOutputs:              raw.PriorOutputs,
			ObservedOutputs:           raw.ObservedOutputs,
			TriggerHash:               raw.TriggerHash,
			ReplacementReasons:        raw.ReplacementReasons,
			AllowedDecisions:          raw.AllowedDecisions,
			PendingReplacementReasons: raw.PendingReplacementReasons,
			ExpectedStableID:          raw.ExpectedStableID,
			DependsOn:                 raw.DependsOn,
			AlreadyGone:               raw.AlreadyGone,
			SensitiveInputs:           raw.SensitiveInputs,
			SensitiveOutputs:          raw.SensitiveOutputs,
		}
	}
	coercePlanFileNumbers(&pf)
	return &pf, nil
}

func coercePlanFileNumbers(pf *PlanFile) {
	jsonvalue.CoerceNumbers(pf.Inputs)
	if pf.Backend != nil {
		jsonvalue.CoerceNumbers(pf.Backend.Body)
	}
	for i := range pf.Steps {
		s := &pf.Steps[i]
		jsonvalue.CoerceNumbers(s.Inputs)
		jsonvalue.CoerceNumbers(s.PriorInputs)
		jsonvalue.CoerceNumbers(s.PriorOutputs)
		jsonvalue.CoerceNumbers(s.ObservedOutputs)
	}
}

func validatePlanStepProjections(s *PlanStep) error {
	if s.Configuration != nil {
		if err := s.Configuration.Validate(); err != nil {
			return fmt.Errorf("%s configuration: %w", s.Address, err)
		}
		if s.Decision == DecisionDestroy && s.Configuration.ContainsPending() {
			return fmt.Errorf("%s destroy configuration cannot contain pending values", s.Address)
		}
		if s.Configuration.Kind != state.ProjectionObject &&
			s.Configuration.Kind != state.ProjectionPending {
			return fmt.Errorf("%s configuration must be an object or pending projection", s.Address)
		}
	}
	if s.PriorConfiguration != nil {
		if err := s.PriorConfiguration.Validate(); err != nil {
			return fmt.Errorf("%s prior-configuration: %w", s.Address, err)
		}
		if s.PriorConfiguration.Kind != state.ProjectionObject {
			return fmt.Errorf("%s prior-configuration must be an object projection", s.Address)
		}
		if s.PriorConfiguration.ContainsPending() {
			return fmt.Errorf("%s prior-configuration cannot contain pending values", s.Address)
		}
	}
	if p := s.PriorTargetConfiguration; p != nil {
		if err := p.Validate(); err != nil {
			return fmt.Errorf("%s prior-target-configuration: %w", s.Address, err)
		}
		if s.PriorBinding == nil || p.Kind != state.ProjectionObject || p.ContainsPending() {
			return fmt.Errorf("%s requires a prior binding and resolved configuration", s.Address)
		}
	}
	return nil
}
