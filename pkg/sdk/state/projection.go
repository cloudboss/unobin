package state

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strconv"

	"github.com/cloudboss/unobin/internal/jsonvalue"
	"github.com/cloudboss/unobin/pkg/asset"
)

type ProjectionKind string

const (
	MaxProjectionDepth = 64
	MaxProjectionNodes = 10000
)

const (
	ProjectionKnown     ProjectionKind = "known"
	ProjectionObject    ProjectionKind = "object"
	ProjectionList      ProjectionKind = "list"
	ProjectionAbsent    ProjectionKind = "absent"
	ProjectionTemporary ProjectionKind = "temporary"
	ProjectionPending   ProjectionKind = "pending"
)

type Classification string

const (
	ClassificationPublic    Classification = "public"
	ClassificationTemporary Classification = "temporary"
)

type Prerequisite struct {
	Address    string `json:"address"`
	View       string `json:"view,omitempty"`
	Generation uint64 `json:"generation,omitempty"`
}

type Projection struct {
	Kind          ProjectionKind        `json:"kind"`
	Type          string                `json:"type,omitempty"`
	Value         any                   `json:"value,omitempty"`
	Members       map[string]Projection `json:"members,omitempty"`
	Items         []Projection          `json:"items,omitempty"`
	Prerequisites []Prerequisite        `json:"prerequisites,omitempty"`
	Allowed       []Classification      `json:"allowed,omitempty"`
}

func (p Projection) Validate() error {
	remaining := MaxProjectionNodes
	return p.validate(0, &remaining)
}

func (p Projection) validate(depth int, remaining *int) error {
	*remaining--
	if depth > MaxProjectionDepth || *remaining < 0 {
		return errors.New("projection exceeds limits")
	}
	noContent := p.Type == "" && p.Value == nil && p.Members == nil && p.Items == nil
	noPending := p.Prerequisites == nil && p.Allowed == nil
	valid := false
	switch p.Kind {
	case ProjectionKnown:
		valid = p.Members == nil && p.Items == nil && noPending &&
			validProjectionScalar(p.Type, p.Value)
	case ProjectionObject:
		valid = p.Type == "" && p.Value == nil && noPending && p.Members != nil && p.Items == nil
	case ProjectionList:
		valid = p.Type == "" && p.Value == nil && noPending && p.Items != nil && p.Members == nil
	case ProjectionTemporary, ProjectionAbsent:
		valid = noContent && noPending
	case ProjectionPending:
		*remaining -= len(p.Prerequisites)
		valid = p.Value == nil && p.Members == nil && p.Items == nil &&
			(p.Type == "" || validProjectionType(p.Type)) && len(p.Allowed) > 0 &&
			validClassifications(p.Allowed) && validPrerequisites(p.Prerequisites) &&
			*remaining >= 0
	}
	if !valid {
		return errors.New("invalid projection fields")
	}
	for _, child := range p.Members {
		if err := child.validate(depth+1, remaining); err != nil {
			return err
		}
	}
	for _, child := range p.Items {
		if err := child.validate(depth+1, remaining); err != nil {
			return err
		}
	}
	return nil
}

func validClassifications(allowed []Classification) bool {
	seen := make(map[Classification]bool, len(allowed))
	for _, c := range allowed {
		if c != ClassificationPublic && c != ClassificationTemporary || seen[c] {
			return false
		}
		seen[c] = true
	}
	return true
}

func validPrerequisites(prereqs []Prerequisite) bool {
	seen := make(map[Prerequisite]bool, len(prereqs))
	for _, pr := range prereqs {
		if pr.Address == "" || seen[pr] {
			return false
		}
		seen[pr] = true
	}
	return true
}

func validProjectionType(name string) bool {
	switch name {
	case "null", "boolean", "string", "integer", "number", "bytes",
		"asset-path", "asset-content", "asset", "object", "list":
		return true
	}
	return false
}

func validProjectionScalar(name string, value any) bool {
	switch v := value.(type) {
	case nil:
		return name == "null"
	case bool:
		return name == "boolean"
	case string:
		return name == "string"
	case int64:
		return name == "integer"
	case float64:
		return name == "number" && !math.IsNaN(v) && !math.IsInf(v, 0)
	case []byte:
		return name == "bytes"
	case asset.PathRef:
		return name == "asset-path"
	case asset.ContentRef:
		return name == "asset-content"
	case asset.Value:
		return name == "asset"
	}
	return false
}

func (p Projection) ContainsPending() bool {
	return p.containsKind(ProjectionPending)
}

func (p Projection) ContainsTemporary() bool {
	return p.containsKind(ProjectionTemporary)
}

func (p Projection) containsKind(kind ProjectionKind) bool {
	if p.Kind == kind {
		return true
	}
	for _, child := range p.Members {
		if child.containsKind(kind) {
			return true
		}
	}
	for _, child := range p.Items {
		if child.containsKind(kind) {
			return true
		}
	}
	return false
}

func (p Projection) MarshalJSON() ([]byte, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := encodeProjectionNode(&buf, p); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func encodeProjectionNode(buf *bytes.Buffer, p Projection) error {
	switch p.Kind {
	case ProjectionAbsent:
		buf.WriteString(`{"kind":"absent"}`)
		return nil
	case ProjectionTemporary:
		buf.WriteString(`{"kind":"temporary"}`)
		return nil
	case ProjectionKnown:
		typeBytes, err := json.Marshal(p.Type)
		if err != nil {
			return err
		}
		valBytes, err := json.Marshal(p.Value)
		if err != nil {
			return err
		}
		buf.WriteString(`{"kind":"known","type":`)
		buf.Write(typeBytes)
		buf.WriteString(`,"value":`)
		buf.Write(valBytes)
		buf.WriteByte('}')
		return nil
	case ProjectionObject:
		buf.WriteString(`{"kind":"object","members":{`)
		for i, name := range slices.Sorted(maps.Keys(p.Members)) {
			if i > 0 {
				buf.WriteByte(',')
			}
			keyBytes, err := json.Marshal(name)
			if err != nil {
				return err
			}
			buf.Write(keyBytes)
			buf.WriteByte(':')
			if err := encodeProjectionNode(buf, p.Members[name]); err != nil {
				return err
			}
		}
		buf.WriteString(`}}`)
		return nil
	case ProjectionList:
		buf.WriteString(`{"items":[`)
		for i, item := range p.Items {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := encodeProjectionNode(buf, item); err != nil {
				return err
			}
		}
		buf.WriteString(`],"kind":"list"}`)
		return nil
	case ProjectionPending:
		allowedBytes, err := json.Marshal(p.Allowed)
		if err != nil {
			return err
		}
		buf.WriteString(`{"allowed":`)
		buf.Write(allowedBytes)
		buf.WriteString(`,"kind":"pending"`)
		if len(p.Prerequisites) > 0 {
			prereqBytes, err := json.Marshal(p.Prerequisites)
			if err != nil {
				return err
			}
			buf.WriteString(`,"prerequisites":`)
			buf.Write(prereqBytes)
		}
		if p.Type != "" {
			typeBytes, err := json.Marshal(p.Type)
			if err != nil {
				return err
			}
			buf.WriteString(`,"type":`)
			buf.Write(typeBytes)
		}
		buf.WriteByte('}')
		return nil
	default:
		return errors.New("invalid projection kind")
	}
}

func (p *Projection) UnmarshalJSON(data []byte) error {
	if err := jsonvalue.CheckStrict(data); err != nil {
		return fmt.Errorf("projection: %w", err)
	}
	remaining := MaxProjectionNodes
	decoded, err := decodeProjectionNode(data, 0, &remaining)
	if err != nil {
		return err
	}
	*p = decoded
	return nil
}

func decodeProjectionNode(data []byte, depth int, remaining *int) (Projection, error) {
	*remaining--
	if depth > MaxProjectionDepth || *remaining < 0 {
		return Projection{}, errors.New("projection exceeds limits")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || fields == nil {
		return Projection{}, errors.New("projection: expected an object")
	}
	rawKind, ok := fields["kind"]
	if !ok {
		return Projection{}, errors.New("projection: missing kind")
	}
	var kindStr string
	if err := unmarshalStrictString(rawKind, &kindStr); err != nil {
		return Projection{}, errors.New("projection: invalid kind")
	}
	decoded := Projection{Kind: ProjectionKind(kindStr)}
	switch decoded.Kind {
	case ProjectionKnown:
		if len(fields) != 3 {
			return Projection{}, errors.New("projection: unexpected field")
		}
		rawType, okType := fields["type"]
		rawVal, okVal := fields["value"]
		if !okType || !okVal {
			return Projection{}, errors.New("projection: missing scalar field")
		}
		if err := unmarshalStrictString(rawType, &decoded.Type); err != nil {
			return Projection{}, errors.New("projection: invalid scalar type")
		}
		val, err := decodeProjectionScalar(rawVal, decoded.Type)
		if err != nil {
			return Projection{}, err
		}
		decoded.Value = val
	case ProjectionObject:
		if len(fields) != 2 {
			return Projection{}, errors.New("projection: unexpected field")
		}
		rawMembers, ok := fields["members"]
		if !ok {
			return Projection{}, errors.New("projection: missing members")
		}
		var memberMap map[string]json.RawMessage
		if err := json.Unmarshal(rawMembers, &memberMap); err != nil || memberMap == nil {
			return Projection{}, errors.New("projection: invalid members")
		}
		decoded.Members = make(map[string]Projection, len(memberMap))
		for name, rawChild := range memberMap {
			child, err := decodeProjectionNode(rawChild, depth+1, remaining)
			if err != nil {
				return Projection{}, err
			}
			decoded.Members[name] = child
		}
	case ProjectionList:
		if len(fields) != 2 {
			return Projection{}, errors.New("projection: unexpected field")
		}
		rawItems, ok := fields["items"]
		if !ok {
			return Projection{}, errors.New("projection: missing items")
		}
		var itemList []json.RawMessage
		if err := json.Unmarshal(rawItems, &itemList); err != nil || itemList == nil {
			return Projection{}, errors.New("projection: invalid items")
		}
		decoded.Items = make([]Projection, len(itemList))
		for i, rawChild := range itemList {
			child, err := decodeProjectionNode(rawChild, depth+1, remaining)
			if err != nil {
				return Projection{}, err
			}
			decoded.Items[i] = child
		}
	case ProjectionAbsent, ProjectionTemporary:
		if len(fields) != 1 {
			return Projection{}, errors.New("projection: unexpected field")
		}
	case ProjectionPending:
		if err := decodePendingFields(fields, &decoded, remaining); err != nil {
			return Projection{}, err
		}
	default:
		return Projection{}, errors.New("projection: invalid kind")
	}
	return decoded, nil
}

func decodePendingFields(
	fields map[string]json.RawMessage, decoded *Projection, remaining *int,
) error {
	for name := range fields {
		switch name {
		case "kind", "type", "allowed", "prerequisites":
		default:
			return errors.New("projection: unexpected field")
		}
	}
	if rawType, ok := fields["type"]; ok {
		if err := unmarshalStrictString(rawType, &decoded.Type); err != nil ||
			!validProjectionType(decoded.Type) {
			return errors.New("projection: invalid pending type")
		}
	}
	rawAllowed, ok := fields["allowed"]
	if !ok {
		return errors.New("projection: missing pending classifications")
	}
	var allowedRaw []json.RawMessage
	if err := json.Unmarshal(rawAllowed, &allowedRaw); err != nil || len(allowedRaw) == 0 {
		return errors.New("projection: invalid pending classifications")
	}
	decoded.Allowed = make([]Classification, len(allowedRaw))
	for i, rawItem := range allowedRaw {
		var label string
		if err := unmarshalStrictString(rawItem, &label); err != nil {
			return errors.New("projection: invalid pending classifications")
		}
		decoded.Allowed[i] = Classification(label)
	}
	if !validClassifications(decoded.Allowed) {
		return errors.New("projection: invalid pending classifications")
	}
	if rawPrereqs, ok := fields["prerequisites"]; ok {
		prereqs, err := decodePrerequisites(rawPrereqs, remaining)
		if err != nil {
			return err
		}
		decoded.Prerequisites = prereqs
	}
	return nil
}

func decodePrerequisites(data []byte, remaining *int) ([]Prerequisite, error) {
	var items []json.RawMessage
	if err := json.Unmarshal(data, &items); err != nil || items == nil {
		return nil, errors.New("projection: invalid prerequisites")
	}
	*remaining -= len(items)
	if *remaining < 0 {
		return nil, errors.New("projection exceeds limits")
	}
	out := make([]Prerequisite, len(items))
	for i, raw := range items {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
			return nil, errors.New("projection: invalid prerequisites")
		}
		var pr Prerequisite
		for name, val := range fields {
			switch name {
			case "address":
				if err := unmarshalStrictString(val, &pr.Address); err != nil {
					return nil, errors.New("projection: invalid prerequisites")
				}
			case "view":
				if err := unmarshalStrictString(val, &pr.View); err != nil {
					return nil, errors.New("projection: invalid prerequisites")
				}
			case "generation":
				gen, err := strconv.ParseUint(string(bytes.TrimSpace(val)), 10, 64)
				if err != nil {
					return nil, errors.New("projection: invalid prerequisites")
				}
				pr.Generation = gen
			default:
				return nil, errors.New("projection: invalid prerequisites")
			}
		}
		out[i] = pr
	}
	if !validPrerequisites(out) {
		return nil, errors.New("projection: invalid prerequisites")
	}
	return out, nil
}

func decodeProjectionScalar(data []byte, kind string) (any, error) {
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return nil, errors.New("projection: missing scalar value")
	}
	switch kind {
	case "null":
		if string(data) != "null" {
			return nil, errors.New("projection: invalid null")
		}
		return nil, nil
	case "boolean":
		switch string(data) {
		case "true":
			return true, nil
		case "false":
			return false, nil
		default:
			return nil, errors.New("projection: invalid boolean")
		}
	case "string":
		var out string
		if err := unmarshalStrictString(data, &out); err != nil {
			return nil, errors.New("projection: invalid string")
		}
		return out, nil
	case "integer":
		out, err := strconv.ParseInt(string(data), 10, 64)
		if err != nil {
			return nil, errors.New("projection: invalid integer")
		}
		return out, nil
	case "number":
		if string(data) == "null" {
			return nil, errors.New("projection: invalid number")
		}
		var out float64
		if err := json.Unmarshal(data, &out); err != nil ||
			math.IsNaN(out) || math.IsInf(out, 0) {
			return nil, errors.New("projection: invalid number")
		}
		return out, nil
	case "bytes":
		if string(data) == "null" {
			return []byte(nil), nil
		}
		if data[0] != '"' {
			return nil, errors.New("projection: invalid bytes")
		}
		var out []byte
		if err := json.Unmarshal(data, &out); err != nil {
			return nil, errors.New("projection: invalid bytes")
		}
		return out, nil
	case "asset-path":
		var out string
		if err := unmarshalStrictString(data, &out); err != nil {
			return nil, errors.New("projection: invalid asset path")
		}
		return asset.PathRef(out), nil
	case "asset-content":
		var out string
		if err := unmarshalStrictString(data, &out); err != nil {
			return nil, errors.New("projection: invalid asset content")
		}
		return asset.ContentRef(out), nil
	case "asset":
		return decodeAssetValue(data)
	default:
		return nil, errors.New("projection: invalid scalar type")
	}
}

func decodeAssetValue(data []byte) (asset.Value, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || fields == nil {
		return asset.Value{}, errors.New("projection: invalid asset value")
	}
	var out asset.Value
	for name, raw := range fields {
		var text string
		if err := unmarshalStrictString(raw, &text); err != nil {
			return asset.Value{}, errors.New("projection: invalid asset value")
		}
		switch name {
		case "path":
			out.Path = asset.PathRef(text)
		case "content":
			out.Content = asset.ContentRef(text)
		case "content-sha256":
			out.ContentSHA256 = text
		case "mode":
			out.Mode = text
		default:
			return asset.Value{}, errors.New("projection: invalid asset value")
		}
	}
	return out, nil
}

func unmarshalStrictString(data []byte, dst *string) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return errors.New("expected string")
	}
	return json.Unmarshal(trimmed, dst)
}

func CompareProjections(planned, actual Projection) error {
	if err := planned.Validate(); err != nil {
		return err
	}
	if err := actual.Validate(); err != nil {
		return err
	}
	return compareProjection(planned, actual, "$")
}

func compareProjection(planned, actual Projection, path string) error {
	mismatch := func(reason string) error { return fmt.Errorf("%s: %s", path, reason) }
	if planned.Kind == ProjectionPending {
		if actual.ContainsPending() {
			return mismatch("value is still pending")
		}
		if actual.Kind == ProjectionAbsent {
			return mismatch("persistence status changed")
		}
		classification := ClassificationPublic
		if actual.ContainsTemporary() {
			classification = ClassificationTemporary
		}
		if !slices.Contains(planned.Allowed, classification) {
			return mismatch("persistence classification changed")
		}
		actualType := actual.Type
		if actual.Kind == ProjectionObject || actual.Kind == ProjectionList {
			actualType = string(actual.Kind)
		}
		if classification == ClassificationPublic && planned.Type != "" &&
			actualType != planned.Type {
			return mismatch("public type changed")
		}
		return nil
	}
	if planned.Kind != actual.Kind {
		return mismatch("persistence status changed")
	}
	switch planned.Kind {
	case ProjectionKnown:
		if planned.Type != actual.Type {
			return mismatch("public type changed")
		}
		if !reflect.DeepEqual(planned.Value, actual.Value) {
			return mismatch("public value changed")
		}
		if number, ok := planned.Value.(float64); ok &&
			math.Signbit(number) != math.Signbit(actual.Value.(float64)) {
			return mismatch("public value changed")
		}
	case ProjectionObject:
		if len(planned.Members) != len(actual.Members) {
			return mismatch("public object members changed")
		}
		for _, name := range slices.Sorted(maps.Keys(planned.Members)) {
			child, exists := actual.Members[name]
			if !exists {
				return mismatch("public object members changed")
			}
			childPath := fmt.Sprintf("%s[%q]", path, name)
			if err := compareProjection(planned.Members[name], child, childPath); err != nil {
				return err
			}
		}
	case ProjectionList:
		if len(planned.Items) != len(actual.Items) {
			return mismatch("public list length changed")
		}
		for i, item := range planned.Items {
			childPath := fmt.Sprintf("%s[%d]", path, i)
			if err := compareProjection(item, actual.Items[i], childPath); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p Projection) PublicValue() (any, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return p.publicValue(), nil
}

func (p *Projection) PublicMap() (map[string]any, error) {
	if p == nil {
		return nil, nil
	}
	value, err := p.PublicValue()
	if err != nil {
		return nil, err
	}
	if value == nil {
		return nil, nil
	}
	object, ok := value.(map[string]any)
	if !ok {
		return nil, errors.New("projection is not an object")
	}
	return object, nil
}

func ProjectPublicMap(values map[string]any) (*Projection, error) {
	if values == nil {
		return nil, nil
	}
	projected, err := ProjectPublic(values)
	if err != nil {
		return nil, err
	}
	return &projected, nil
}

func (p *Projection) Clone() *Projection {
	if p == nil {
		return nil
	}
	copied := p.cloneValue()
	return &copied
}

func (p Projection) cloneValue() Projection {
	out := p
	if raw, ok := p.Value.([]byte); ok {
		out.Value = slices.Clone(raw)
	}
	if p.Members != nil {
		out.Members = make(map[string]Projection, len(p.Members))
		for k, v := range p.Members {
			out.Members[k] = v.cloneValue()
		}
	}
	if p.Items != nil {
		out.Items = make([]Projection, len(p.Items))
		for i, item := range p.Items {
			out.Items[i] = item.cloneValue()
		}
	}
	if p.Prerequisites != nil {
		out.Prerequisites = slices.Clone(p.Prerequisites)
	}
	if p.Allowed != nil {
		out.Allowed = slices.Clone(p.Allowed)
	}
	return out
}

func (p Projection) publicValue() any {
	switch p.Kind {
	case ProjectionKnown:
		if raw, ok := p.Value.([]byte); ok {
			return slices.Clone(raw)
		}
		return p.Value
	case ProjectionObject:
		value := make(map[string]any, len(p.Members))
		for name, child := range p.Members {
			if child.Kind == ProjectionTemporary || child.Kind == ProjectionAbsent ||
				child.Kind == ProjectionPending {
				continue
			}
			value[name] = child.publicValue()
		}
		return value
	case ProjectionList:
		value := make([]any, len(p.Items))
		for i, child := range p.Items {
			value[i] = child.publicValue()
		}
		return value
	}
	return nil
}

type publicContainer struct {
	pointer uintptr
	isList  bool
}

func ProjectPublic(value any) (Projection, error) {
	remaining := MaxProjectionNodes
	return projectPublicNode(value, 0, &remaining, map[publicContainer]bool{})
}

func projectPublicNode(
	value any, depth int, remaining *int, active map[publicContainer]bool,
) (Projection, error) {
	*remaining--
	if depth > MaxProjectionDepth || *remaining < 0 {
		return Projection{}, errors.New("public value exceeds projection limits")
	}
	switch v := value.(type) {
	case nil:
		return Projection{Kind: ProjectionKnown, Type: "null", Value: nil}, nil
	case bool:
		return Projection{Kind: ProjectionKnown, Type: "boolean", Value: v}, nil
	case string:
		return Projection{Kind: ProjectionKnown, Type: "string", Value: v}, nil
	case int64:
		return Projection{Kind: ProjectionKnown, Type: "integer", Value: v}, nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return Projection{}, errors.New("public number must be finite")
		}
		return Projection{Kind: ProjectionKnown, Type: "number", Value: v}, nil
	case []byte:
		return Projection{Kind: ProjectionKnown, Type: "bytes", Value: slices.Clone(v)}, nil
	case asset.PathRef:
		return Projection{Kind: ProjectionKnown, Type: "asset-path", Value: v}, nil
	case asset.ContentRef:
		return Projection{Kind: ProjectionKnown, Type: "asset-content", Value: v}, nil
	case asset.Value:
		return Projection{Kind: ProjectionKnown, Type: "asset", Value: v}, nil
	case map[string]any:
		c := publicContainer{pointer: reflect.ValueOf(v).Pointer()}
		if c.pointer != 0 && len(v) != 0 {
			if active[c] {
				return Projection{}, errors.New("public value cannot contain cycles")
			}
			active[c] = true
			defer delete(active, c)
		}
		members := make(map[string]Projection, len(v))
		for name, child := range v {
			projected, err := projectPublicNode(child, depth+1, remaining, active)
			if err != nil {
				return Projection{}, err
			}
			members[name] = projected
		}
		return Projection{Kind: ProjectionObject, Members: members}, nil
	case []any:
		c := publicContainer{pointer: reflect.ValueOf(v).Pointer(), isList: true}
		if c.pointer != 0 && len(v) != 0 {
			if active[c] {
				return Projection{}, errors.New("public value cannot contain cycles")
			}
			active[c] = true
			defer delete(active, c)
		}
		items := make([]Projection, len(v))
		for i, child := range v {
			projected, err := projectPublicNode(child, depth+1, remaining, active)
			if err != nil {
				return Projection{}, err
			}
			items[i] = projected
		}
		return Projection{Kind: ProjectionList, Items: items}, nil
	default:
		return Projection{}, errors.New("unsupported public projection type")
	}
}
