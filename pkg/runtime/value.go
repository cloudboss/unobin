package runtime

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"

	"github.com/cloudboss/unobin/pkg/asset"
)

type valueKind uint8

const (
	valueNull valueKind = iota
	valueScalar
	valueObject
	valueList
	valuePending
	valueAbsent
)

type lookupOrigin struct {
	address    string
	binding    string
	generation uint64
}

type valuePrerequisite struct {
	address    string
	view       string
	generation uint64
}

type valueLifetime uint8

const (
	lifetimePublic valueLifetime = 1 << iota
	lifetimeTemporary
)

type evaluatedEntry struct {
	key   *evaluatedValue
	value *evaluatedValue
}

type evaluatedValue struct {
	scopeOwned      bool
	kind            valueKind
	scalar          any
	members         map[string]*evaluatedValue
	elements        []*evaluatedValue
	origins         []lookupOrigin
	domainOrigins   []lookupOrigin
	evalPrereqs     []valuePrerequisite
	pendingPrereqs  []valuePrerequisite
	lifetimes       valueLifetime
	waitingContext  string
	displayRefs     []string
	pendingPath     bool
	referencePath   string
	definiteMembers map[string]bool
	pendingDomain   bool
}

type valueContainer struct {
	pointer uintptr
	kind    valueKind
	length  int
}

func newEvaluatedValue(value any) (*evaluatedValue, error) {
	if existing, ok := value.(*evaluatedValue); ok {
		if existing == nil {
			return nil, errors.New("evaluated value is missing")
		}
		return existing, nil
	}
	return buildEvaluatedValue(value, map[valueContainer]bool{})
}

func buildEvaluatedValue(value any, active map[valueContainer]bool) (*evaluatedValue, error) {
	var container valueContainer
	switch v := value.(type) {
	case map[string]any:
		container = valueContainer{reflect.ValueOf(v).Pointer(), valueObject, len(v)}
	case []any:
		container = valueContainer{reflect.ValueOf(v).Pointer(), valueList, len(v)}
	}
	if container.pointer != 0 && container.length != 0 {
		if active[container] {
			return nil, errors.New("evaluated values cannot contain cycles")
		}
		active[container] = true
		defer delete(active, container)
	}
	return copyEvaluatedValue(value, active)
}

func copyEvaluatedValue(value any, active map[valueContainer]bool) (*evaluatedValue, error) {
	switch v := value.(type) {
	case *evaluatedValue:
		if v == nil {
			return nil, errors.New("evaluated value is missing")
		}
		return v, nil
	case nil:
		return &evaluatedValue{kind: valueNull, lifetimes: lifetimePublic}, nil
	case bool, string, int64, float64, asset.PathRef, asset.ContentRef, asset.Value:
		return &evaluatedValue{kind: valueScalar, scalar: v, lifetimes: lifetimePublic}, nil
	case []byte:
		return &evaluatedValue{
			kind: valueScalar, scalar: slices.Clone(v), lifetimes: lifetimePublic,
		}, nil
	case map[string]any:
		members := make(map[string]*evaluatedValue, len(v))
		for key, child := range v {
			evaluated, err := buildEvaluatedValue(child, active)
			if err != nil {
				return nil, err
			}
			members[key] = evaluated
		}
		return &evaluatedValue{kind: valueObject, members: members, lifetimes: lifetimePublic}, nil
	case []any:
		elements := make([]*evaluatedValue, len(v))
		for i, child := range v {
			evaluated, err := buildEvaluatedValue(child, active)
			if err != nil {
				return nil, err
			}
			elements[i] = evaluated
		}
		return &evaluatedValue{kind: valueList, elements: elements, lifetimes: lifetimePublic}, nil
	case PendingValue:
		prereqs := make([]valuePrerequisite, len(v.Refs))
		for i, address := range v.Refs {
			prereqs[i] = valuePrerequisite{address: address}
		}
		pending := pendingEvaluatedValue(prereqs, nil, lifetimePublic)
		pending.displayRefs = slices.Clone(v.Refs)
		return pending, nil
	default:
		return nil, fmt.Errorf("unsupported evaluated value type %T", value)
	}
}

func objectEvaluatedValue(members map[string]*evaluatedValue) *evaluatedValue {
	return &evaluatedValue{
		kind:      valueObject,
		members:   maps.Clone(members),
		lifetimes: lifetimePublic,
	}
}

func listEvaluatedValue(elements []*evaluatedValue) *evaluatedValue {
	return &evaluatedValue{
		kind:      valueList,
		elements:  slices.Clone(elements),
		lifetimes: lifetimePublic,
	}
}

func pendingEvaluatedValue(
	prereqs []valuePrerequisite, origins []lookupOrigin, lifetimes valueLifetime,
) *evaluatedValue {
	return &evaluatedValue{
		kind:           valuePending,
		pendingPrereqs: slices.Clone(prereqs),
		origins:        slices.Clone(origins),
		lifetimes:      lifetimes,
	}
}

func (v *evaluatedValue) isPending() bool {
	return v == nil || v.kind == valuePending || v.pendingDomain
}

func (v *evaluatedValue) hasPending() bool {
	if v == nil || v.kind == valuePending || v.pendingDomain {
		return true
	}
	for _, child := range v.members {
		if child.hasPending() {
			return true
		}
	}
	for _, child := range v.elements {
		if child.hasPending() {
			return true
		}
	}
	return false
}

func (v *evaluatedValue) hasTemporaryOrigin() bool {
	return v != nil && (len(v.origins) > 0 || len(v.domainOrigins) > 0)
}

func (v *evaluatedValue) withOrigins(origins ...lookupOrigin) *evaluatedValue {
	if v == nil || len(origins) == 0 {
		return v
	}
	copied := *v
	copied.origins = mergeOrigins(v.origins, origins)
	if copied.kind == valuePending || copied.pendingDomain {
		copied.lifetimes |= lifetimeTemporary
	} else {
		copied.lifetimes = lifetimeTemporary
	}
	return &copied
}

func (v *evaluatedValue) member(key string) (*evaluatedValue, bool) {
	if v == nil || v.kind != valueObject {
		return nil, false
	}
	child, ok := v.members[key]
	if !ok {
		return nil, false
	}
	domain := v.domainOrigins
	if v.definiteMembers[key] {
		domain = nil
	}
	res := attachParentMetadata(child, v.origins, domain, v.evalPrereqs)
	return withChildReferencePath(res, v, key, -1), true
}

func (v *evaluatedValue) element(index int) (*evaluatedValue, bool) {
	if v == nil || v.kind != valueList || index < 0 || index >= len(v.elements) {
		return nil, false
	}
	res := attachParentMetadata(
		v.elements[index], v.origins, v.domainOrigins, v.evalPrereqs,
	)
	return withChildReferencePath(res, v, "", index), true
}

func withChildReferencePath(
	child, parent *evaluatedValue, key string, index int,
) *evaluatedValue {
	if child == nil || child.referencePath != "" || parent.referencePath == "" {
		return child
	}
	if child.kind != valueObject && child.kind != valueList {
		return child
	}
	copied := *child
	switch {
	case parent.hasTemporaryOrigin():
		copied.referencePath = parent.referencePath + "[temporary]"
	case index >= 0:
		copied.referencePath = fmt.Sprintf("%s[%d]", parent.referencePath, index)
	default:
		copied.referencePath = parent.referencePath + "." + key
	}
	return &copied
}

func (v *evaluatedValue) entries() ([]evaluatedEntry, error) {
	if v == nil {
		return nil, errors.New("evaluated value is missing")
	}
	switch v.kind {
	case valueObject:
		keys := sortedKeys(v.members)
		out := make([]evaluatedEntry, 0, len(keys))
		for _, name := range keys {
			k := &evaluatedValue{kind: valueScalar, scalar: name, lifetimes: lifetimePublic}
			k = attachParentMetadata(k, v.origins, v.domainOrigins, v.evalPrereqs)
			val, _ := v.member(name)
			out = append(out, evaluatedEntry{key: k, value: val})
		}
		return out, nil
	case valueList:
		out := make([]evaluatedEntry, 0, len(v.elements))
		for i := range v.elements {
			k := &evaluatedValue{kind: valueScalar, scalar: int64(i), lifetimes: lifetimePublic}
			k = attachParentMetadata(k, v.origins, v.domainOrigins, v.evalPrereqs)
			val, _ := v.element(i)
			out = append(out, evaluatedEntry{key: k, value: val})
		}
		return out, nil
	default:
		return nil, fmt.Errorf("eval: comprehension source must be a list or map, got %s",
			evaluatedTypeMessage(v))
	}
}

func attachParentMetadata(
	child *evaluatedValue,
	parentOrigins, domainOrigins []lookupOrigin,
	parentEvalPrereqs []valuePrerequisite,
) *evaluatedValue {
	if child == nil ||
		(len(parentOrigins) == 0 && len(domainOrigins) == 0 && len(parentEvalPrereqs) == 0) {
		return child
	}
	copied := *child
	if len(parentOrigins) > 0 || len(domainOrigins) > 0 {
		copied.origins = mergeOrigins(copied.origins, parentOrigins, domainOrigins)
		if copied.kind == valuePending || copied.pendingDomain {
			copied.lifetimes |= lifetimeTemporary
		} else {
			copied.lifetimes = lifetimeTemporary
		}
	}
	if len(parentEvalPrereqs) > 0 {
		copied.evalPrereqs = mergePrereqs(copied.evalPrereqs, parentEvalPrereqs)
	}
	return &copied
}

func (v *evaluatedValue) ordinary() (any, error) {
	return v.materializeOrdinary(true)
}

// knownOrdinary returns the Go value when v and its children are known,
// ignoring eager evalPrereqs so operators can evaluate known winners.
func (v *evaluatedValue) knownOrdinary() (any, error) {
	return v.materializeOrdinary(false)
}

func (v *evaluatedValue) materializeOrdinary(requireEvalPrereqs bool) (any, error) {
	if v == nil {
		return nil, errors.New("evaluated value is missing")
	}
	if v.pendingDomain {
		return nil, pendingError(v.pendingPrereqs, v.waitingContext)
	}
	if v.kind == valuePending {
		return nil, pendingError(v.pendingPrereqs, v.waitingContext)
	}
	if requireEvalPrereqs && len(v.evalPrereqs) > 0 {
		return nil, pendingError(v.evalPrereqs, v.waitingContext)
	}
	switch v.kind {
	case valueNull, valueAbsent:
		return nil, nil
	case valueScalar:
		if raw, ok := v.scalar.([]byte); ok {
			return slices.Clone(raw), nil
		}
		return v.scalar, nil
	case valueObject:
		members := make(map[string]any, len(v.members))
		for key, child := range v.members {
			plain, err := child.materializeOrdinary(requireEvalPrereqs)
			if err != nil {
				return nil, err
			}
			members[key] = plain
		}
		return members, nil
	case valueList:
		elements := make([]any, len(v.elements))
		for i, child := range v.elements {
			plain, err := child.materializeOrdinary(requireEvalPrereqs)
			if err != nil {
				return nil, err
			}
			elements[i] = plain
		}
		return elements, nil
	default:
		return nil, errors.New("invalid evaluated value kind")
	}
}

func pendingError(prereqs []valuePrerequisite, waitingContext string) error {
	if len(prereqs) == 0 {
		return ErrEvalNotFound
	}
	err := fmt.Errorf("eval: %s: %w", prereqs[0].address, ErrEvalNotFound)
	if waitingContext != "" {
		return fmt.Errorf("%s: %w", waitingContext, err)
	}
	return err
}

func (v *evaluatedValue) ordinaryMap() (map[string]any, error) {
	plain, err := v.ordinary()
	if err != nil {
		return nil, err
	}
	if plain == nil {
		return nil, nil
	}
	object, ok := plain.(map[string]any)
	if !ok {
		return nil, errors.New("evaluated value is not an object")
	}
	return object, nil
}

func (v *evaluatedValue) display() (any, error) {
	if v == nil {
		return nil, errors.New("evaluated value is missing")
	}
	if v.pendingDomain {
		return PendingValue{Refs: pendingDisplayReferences(v)}, nil
	}
	switch v.kind {
	case valuePending:
		return PendingValue{Refs: pendingDisplayReferences(v)}, nil
	case valueNull, valueAbsent:
		return nil, nil
	case valueScalar:
		if raw, ok := v.scalar.([]byte); ok {
			return slices.Clone(raw), nil
		}
		return v.scalar, nil
	case valueObject:
		out := make(map[string]any, len(v.members))
		for key, child := range v.members {
			plain, err := child.display()
			if err != nil {
				return nil, err
			}
			out[key] = plain
		}
		return out, nil
	case valueList:
		out := make([]any, len(v.elements))
		for i, child := range v.elements {
			plain, err := child.display()
			if err != nil {
				return nil, err
			}
			out[i] = plain
		}
		return out, nil
	default:
		return nil, errors.New("invalid evaluated value kind")
	}
}

func (v *evaluatedValue) displayMap() (map[string]any, error) {
	plain, err := v.display()
	if err != nil {
		return nil, err
	}
	object, ok := plain.(map[string]any)
	if !ok {
		return nil, errors.New("evaluated value is not an object")
	}
	return object, nil
}

func (v evaluatedValue) MarshalJSON() ([]byte, error) {
	return nil, errors.New("live evaluated values require a durable projection")
}

func valueOrigins(values ...*evaluatedValue) []lookupOrigin {
	var out []lookupOrigin
	var seen map[lookupOrigin]bool
	var visit func(*evaluatedValue)
	visit = func(v *evaluatedValue) {
		if v == nil {
			return
		}
		for _, o := range v.origins {
			if seen == nil {
				seen = map[lookupOrigin]bool{}
			}
			if !seen[o] {
				seen[o] = true
				out = append(out, o)
			}
		}
		for _, o := range v.domainOrigins {
			if seen == nil {
				seen = map[lookupOrigin]bool{}
			}
			if !seen[o] {
				seen[o] = true
				out = append(out, o)
			}
		}
		for _, key := range sortedKeys(v.members) {
			visit(v.members[key])
		}
		for _, child := range v.elements {
			visit(child)
		}
	}
	for _, v := range values {
		visit(v)
	}
	return out
}

func valueEvalPrereqs(values ...*evaluatedValue) []valuePrerequisite {
	return collectPrereqs(true, values...)
}

func valuePendingPrereqs(values ...*evaluatedValue) []valuePrerequisite {
	return collectPrereqs(false, values...)
}

func collectPrereqs(includeEval bool, values ...*evaluatedValue) []valuePrerequisite {
	var out []valuePrerequisite
	var seen map[valuePrerequisite]bool
	add := func(list []valuePrerequisite) {
		for _, p := range list {
			if seen == nil {
				seen = map[valuePrerequisite]bool{}
			}
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	var visit func(*evaluatedValue)
	visit = func(v *evaluatedValue) {
		if v == nil {
			return
		}
		add(v.pendingPrereqs)
		if includeEval {
			add(v.evalPrereqs)
		}
		for _, key := range sortedKeys(v.members) {
			visit(v.members[key])
		}
		for _, child := range v.elements {
			visit(child)
		}
	}
	for _, v := range values {
		visit(v)
	}
	return out
}

func controlledValue(value *evaluatedValue, controls ...*evaluatedValue) *evaluatedValue {
	if value == nil {
		return nil
	}
	ctrlOrigins := valueOrigins(controls...)
	ctrlPrereqs := valueEvalPrereqs(controls...)
	if len(ctrlOrigins) == 0 && len(ctrlPrereqs) == 0 {
		return value
	}
	copied := *value
	if len(ctrlOrigins) > 0 {
		copied.origins = mergeOrigins(copied.origins, ctrlOrigins)
		if copied.kind == valuePending || copied.pendingDomain {
			copied.lifetimes |= lifetimeTemporary
		} else {
			copied.lifetimes = lifetimeTemporary
		}
	}
	if len(ctrlPrereqs) > 0 {
		copied.evalPrereqs = mergePrereqs(copied.evalPrereqs, ctrlPrereqs)
	}
	return &copied
}

func pendingDisplayReferences(value *evaluatedValue) []string {
	if value == nil {
		return nil
	}
	if value.kind == valuePending && len(value.displayRefs) > 0 {
		return slices.Clone(value.displayRefs)
	}
	var refs []string
	if value.pendingDomain && len(value.displayRefs) > 0 {
		refs = append(refs, value.displayRefs...)
	}
	for _, key := range sortedKeys(value.members) {
		refs = append(refs, pendingDisplayReferences(value.members[key])...)
	}
	for _, child := range value.elements {
		refs = append(refs, pendingDisplayReferences(child)...)
	}
	if len(refs) == 0 {
		for _, p := range value.pendingPrereqs {
			refs = append(refs, p.address)
		}
	}
	return dedupe(refs)
}

func mergeOrigins(lists ...[]lookupOrigin) []lookupOrigin {
	total := 0
	for _, list := range lists {
		total += len(list)
	}
	if total == 0 {
		return nil
	}
	out := make([]lookupOrigin, 0, total)
	seen := make(map[lookupOrigin]bool, total)
	for _, list := range lists {
		for _, o := range list {
			if !seen[o] {
				seen[o] = true
				out = append(out, o)
			}
		}
	}
	return out
}

func mergePrereqs(lists ...[]valuePrerequisite) []valuePrerequisite {
	total := 0
	for _, list := range lists {
		total += len(list)
	}
	if total == 0 {
		return nil
	}
	out := make([]valuePrerequisite, 0, total)
	seen := make(map[valuePrerequisite]bool, total)
	for _, list := range lists {
		for _, p := range list {
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	return out
}
