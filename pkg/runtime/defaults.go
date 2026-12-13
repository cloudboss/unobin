package runtime

import (
	"fmt"
	"reflect"
	"strings"
	"sync"

	"github.com/cloudboss/unobin/pkg/encoding/ub"
	"github.com/cloudboss/unobin/pkg/lang"
)

type defaultLiterals struct {
	mu          sync.Mutex
	expressions map[string]lang.Expr
}

func (d *defaultLiterals) parse(src string) (lang.Expr, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if expr, ok := d.expressions[src]; ok {
		return expr, nil
	}
	expr, err := lang.ParseExpr("default", []byte(src))
	if err != nil {
		return nil, err
	}
	if d.expressions == nil {
		d.expressions = map[string]lang.Expr{}
	}
	d.expressions[src] = expr
	return expr, nil
}

// LiteralConstraintInputs evaluates a node body without stack or upstream
// values. Objects and lists retain their known parts, and omitted fields
// receive their declared defaults. A non-object body returns a nil map.
func LiteralConstraintInputs(
	body lang.Expr, specs []lang.DefaultSpec,
) (map[string]any, error) {
	object, ok := body.(*lang.ObjectLit)
	if !ok {
		return nil, nil
	}
	scope := &EvalContext{literalOnly: true}
	values := make(map[string]any, len(object.Fields))
	for _, field := range object.Fields {
		if field.Key.Kind == lang.FieldIdent && !field.Key.IsMeta() {
			value, err := evaluate(field.Value, scope)
			if err != nil {
				return nil, err
			}
			values[field.Key.Name], err = value.display()
			if err != nil {
				return nil, err
			}
		}
	}
	var cache defaultLiterals
	return values, cache.overlayDefaults(values, specs, nil)
}

// applyInputDefaults fills the node type's declared defaults into the
// evaluated inputs. unresolved names the fields still waiting on an
// upstream output, which keep their pending placeholder rather than
// taking a default. A node without a library record or declared
// defaults changes nothing.
func (e *Executor) applyInputDefaults(
	rs *runState, n *Node, inputs map[string]any, unresolved map[string][]string,
) error {
	return rs.applyInputDefaultsForLibrary(n, e.librariesFor(n)[n.Alias], inputs, unresolved)
}

func (rs *runState) applyInputDefaultsForLibrary(
	n *Node, lib *Library, inputs map[string]any, unresolved map[string][]string,
) error {
	if lib == nil {
		return nil
	}
	specs := lib.Defaults[string(n.Category())+"."+n.Export()]
	if len(specs) == 0 {
		return nil
	}
	if err := rejectNullForNonPointerDefaults(n, lib, inputs, specs); err != nil {
		return err
	}
	return rs.defaults.overlayDefaults(inputs, specs, unresolved)
}

func rejectNullForNonPointerDefaults(
	n *Node, lib *Library, inputs map[string]any, specs []lang.DefaultSpec,
) error {
	inputType := defaultReceiverType(n, lib)
	if inputType == nil {
		return nil
	}
	for _, spec := range specs {
		if spec.Optional {
			continue
		}
		path, ok := strings.CutPrefix(spec.Field, "input.")
		if !ok {
			continue
		}
		segments := strings.Split(path, ".")
		value, ok := defaultInputValue(inputs, segments)
		if !ok || value != nil {
			continue
		}
		fieldType, ok := defaultFieldType(inputType, segments)
		if !ok || nullableDefaultFieldType(fieldType) {
			continue
		}
		return fmt.Errorf("field %q: required but is null", strings.Join(segments, "."))
	}
	return nil
}

func defaultReceiverType(n *Node, lib *Library) reflect.Type {
	var t reflect.Type
	switch n.Category() {
	case NodeResource:
		if reg := lib.Resources[n.Export()]; reg != nil {
			t = registrationInputType(reg)
		}
	case NodeDataSource:
		if reg := lib.DataSources[n.Export()]; reg != nil {
			t = registrationInputType(reg)
		}
	case NodeAction:
		if reg := lib.Actions[n.Export()]; reg != nil {
			t = registrationInputType(reg)
		}
	}
	if t == nil {
		return nil
	}
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil
	}
	return t
}

func defaultInputValue(inputs map[string]any, segments []string) (any, bool) {
	var current any = inputs
	for _, segment := range segments {
		object, ok := current.(map[string]any)
		if !ok {
			return nil, false
		}
		var present bool
		current, present = object[segment]
		if !present {
			return nil, false
		}
	}
	return current, true
}

func defaultFieldType(t reflect.Type, segments []string) (reflect.Type, bool) {
	for i, segment := range segments {
		structType := defaultStructType(t)
		if structType == nil {
			return nil, false
		}
		var found bool
		for field := range structType.Fields() {
			squashed := defaultFieldSquashed(field)
			if !field.IsExported() && (!field.Anonymous || !squashed) {
				continue
			}
			if squashed {
				if fieldType, ok := defaultFieldType(field.Type, segments[i:]); ok {
					return fieldType, true
				}
				continue
			}
			key, skip := ubFieldKey(field)
			if skip || key != segment {
				continue
			}
			if i == len(segments)-1 {
				return field.Type, true
			}
			t = field.Type
			found = true
			break
		}
		if !found {
			return nil, false
		}
	}
	return nil, false
}

func defaultStructType(t reflect.Type) reflect.Type {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil
	}
	return t
}

func defaultFieldSquashed(field reflect.StructField) bool {
	return ub.ParseTag(field.Tag.Get("ub")).Squash
}

func nullableDefaultFieldType(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Interface, reflect.Pointer:
		return true
	default:
		return false
	}
}

// overlayDefaults fills declared Value defaults into a body's evaluated
// inputs. A default applies when its field is left out and is not still
// waiting on an upstream output; a value the body set stays, null and
// the zero value included. A dotted field applies only when every
// parent object is present, so an absent optional object is not
// invented; an Optional marker fills nothing. The literal source in a
// spec evaluates with an empty context, and one that does not reduce
// reports an error naming the field.
func (d *defaultLiterals) overlayDefaults(
	inputs map[string]any, specs []lang.DefaultSpec, unresolved map[string][]string,
) error {
	for _, s := range specs {
		if s.Optional {
			continue
		}
		path, ok := strings.CutPrefix(s.Field, "input.")
		if !ok {
			continue
		}
		segments := strings.Split(path, ".")
		if _, pending := unresolved[segments[0]]; pending && len(segments) == 1 {
			continue
		}
		target := inputs
		for _, parent := range segments[:len(segments)-1] {
			child, ok := target[parent].(map[string]any)
			if !ok {
				target = nil
				break
			}
			target = child
		}
		if target == nil {
			continue
		}
		leaf := segments[len(segments)-1]
		if _, ok := target[leaf]; ok {
			continue
		}
		val, err := d.evalDefaultLiteral(path, s.Value)
		if err != nil {
			return err
		}
		target[leaf] = val
	}
	return nil
}

// evalDefaultLiteral reduces a default's literal source to its value.
func (d *defaultLiterals) evalDefaultLiteral(field, src string) (any, error) {
	expr, err := d.parse(src)
	if err != nil {
		return nil, fmt.Errorf("default for %q: %w", field, err)
	}
	v, err := Eval(expr, &EvalContext{})
	if err != nil {
		return nil, fmt.Errorf("default for %q: %w", field, err)
	}
	return v, nil
}
