package runtime

import (
	"fmt"

	"github.com/cloudboss/unobin/pkg/diagnostic"
	"github.com/cloudboss/unobin/pkg/lang"
)

func evaluateBody(body lang.Expr, scope *EvalContext) (*evaluatedValue, error) {
	object, ok := body.(*lang.ObjectLit)
	if !ok {
		return nil, fmt.Errorf("body must be an object literal")
	}
	members := make(map[string]*evaluatedValue, len(object.Fields))
	for _, field := range object.Fields {
		if field.Key.Kind != lang.FieldIdent || field.Key.IsMeta() {
			continue
		}
		value, err := evaluate(field.Value, scope)
		if err != nil {
			return nil, diagnostic.Context(fmt.Sprintf("field %q", field.Key.Name), err)
		}
		members[field.Key.Name] = value
	}
	return objectEvaluatedValue(members), nil
}

func evaluateConfiguration(body lang.Expr, scope *EvalContext) (*evaluatedValue, error) {
	if _, ok := body.(*lang.ObjectLit); ok {
		return evaluateBody(body, scope)
	}
	value, err := evaluate(body, scope)
	if err != nil {
		return nil, err
	}
	if value.kind != valueObject && value.kind != valuePending {
		return nil, fmt.Errorf("configuration body must evaluate to an object, got %s",
			evaluatedTypeMessage(value))
	}
	return value, nil
}

func seedScopeValue(
	scope *EvalContext, kind Category, address, key string, source any,
) error {
	value, err := newEvaluatedValue(source)
	if err != nil {
		return err
	}
	plain, err := value.display()
	if err != nil {
		return err
	}
	path, ok := addressValuePath(address)
	if !ok {
		return fmt.Errorf("invalid value address %s", address)
	}
	cat := string(kind)
	target := scopeMapForCategory(scope, kind)
	if scope.valueRoots == nil {
		scope.valueRoots = map[string]*evaluatedValue{}
	}
	if scope.valueRoots[cat] == nil && len(target) > 0 {
		existing, err := newEvaluatedValue(target)
		if err != nil {
			return err
		}
		scope.valueRoots[cat] = existing
	}
	fullPath := path
	if key != "" {
		fullPath = append(append([]string(nil), path...), key)
	}
	scope.valueRoots[cat] = setValuePath(scope.valueRoots[cat], fullPath, value)
	if key == "" {
		seedAddress(target, address, plain)
	} else {
		seedAddressInstance(target, address, key, plain)
	}
	return nil
}

func setValuePath(root *evaluatedValue, path []string, value *evaluatedValue) *evaluatedValue {
	if len(path) == 0 {
		return value
	}
	if root == nil || root.kind != valueObject {
		root = objectEvaluatedValue(nil)
	}
	result := objectEvaluatedValue(root.members)
	if result.members == nil {
		result.members = map[string]*evaluatedValue{}
	}
	result.members[path[0]] = setValuePath(root.members[path[0]], path[1:], value)
	return result
}
