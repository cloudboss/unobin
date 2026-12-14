package runtime

import (
	"fmt"
	"maps"
	"strings"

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

func evaluateConfiguration(
	body lang.Expr, scope *EvalContext, lib *Library,
) (*evaluatedValue, error) {
	var value *evaluatedValue
	var err error
	if _, ok := body.(*lang.ObjectLit); ok {
		value, err = evaluateBody(body, scope)
	} else {
		value, err = evaluate(body, scope)
	}
	if err != nil {
		return nil, err
	}
	if value.kind != valueObject && value.kind != valuePending {
		return nil, fmt.Errorf("configuration body must evaluate to an object, got %s",
			evaluatedTypeMessage(value))
	}
	return configurationWithDefaults(lib, value)
}

func seedScopeValue(
	scope *EvalContext, kind Category, address, key string, source any,
) error {
	value, err := newEvaluatedValue(source)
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
	keyed := key != "" || scope.repeated[declarationAddress(address)]
	fullPath := path
	if keyed {
		fullPath = append(append([]string(nil), path...), key)
	}
	displayPrefix := cat + "." + strings.Join(path, ".")
	if keyed {
		displayPrefix = instanceAddress(displayPrefix, key)
	}
	value = rebaseDisplayRefs(value, displayPrefix)
	if value.kind == valueObject {
		copied := *value
		copied.referencePath = displayPrefix
		value = &copied
	}
	plain, err := value.display()
	if err != nil {
		return err
	}
	scope.valueRoots[cat] = setValuePath(scope.valueRoots[cat], fullPath, value)
	if !keyed {
		seedAddress(target, address, plain)
	} else {
		seedAddressInstance(target, address, key, plain)
	}
	scope.locals.invalidate()
	return nil
}

func rebaseDisplayRefs(value *evaluatedValue, prefix string) *evaluatedValue {
	if value == nil || !value.hasPending() {
		return value
	}
	if value.kind == valuePending || value.pendingDomain {
		copied := *value
		copied.displayRefs = []string{prefix}
		return &copied
	}
	switch value.kind {
	case valueObject:
		copied := *value
		copied.members = make(map[string]*evaluatedValue, len(value.members))
		for name, child := range value.members {
			copied.members[name] = rebaseDisplayRefs(child, prefix+"."+name)
		}
		return &copied
	case valueList:
		copied := *value
		copied.elements = make([]*evaluatedValue, len(value.elements))
		for i, child := range value.elements {
			copied.elements[i] = rebaseDisplayRefs(child, fmt.Sprintf("%s[%d]", prefix, i))
		}
		return &copied
	default:
		return value
	}
}

func (v *evaluatedValue) scopeSnapshot() *evaluatedValue {
	if !v.scopeOwned {
		return v
	}
	result := *v
	result.scopeOwned = false
	result.members = make(map[string]*evaluatedValue, len(v.members))
	for name, child := range v.members {
		result.members[name] = child.scopeSnapshot()
	}
	return &result
}

func seedEmptyRepeatedNode(scope *EvalContext, node *Node, nonpersistent bool) {
	target := scopeMapForCategory(scope, node.Category())
	seedAddress(target, node.Address, map[string]any{})
	path, ok := addressValuePath(node.Address)
	if !ok {
		return
	}
	empty := objectEvaluatedValue(nil)
	if nonpersistent {
		empty = empty.withOrigins(lookupOrigin{
			address: node.Address,
			binding: bindingLabel(node),
		})
	}
	cat := string(node.Category())
	if scope.valueRoots == nil {
		scope.valueRoots = map[string]*evaluatedValue{}
	}
	scope.valueRoots[cat] = setValuePath(scope.valueRoots[cat], path, empty)
}

func setValuePath(root *evaluatedValue, path []string, value *evaluatedValue) *evaluatedValue {
	if len(path) == 0 {
		return value
	}
	if root == nil || root.kind != valueObject {
		root = objectEvaluatedValue(nil)
	} else if !root.scopeOwned {
		copied := *root
		copied.members = maps.Clone(root.members)
		root = &copied
	}
	root.scopeOwned = true
	if root.members == nil {
		root.members = map[string]*evaluatedValue{}
	}
	root.members[path[0]] = setValuePath(root.members[path[0]], path[1:], value)
	return root
}
