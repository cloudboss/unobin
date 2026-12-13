package document

import (
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

var yamlErrorLine = regexp.MustCompile(`line ([0-9]+)`)

func DecodeYAML(text string) (any, error) {
	values, err := decodeYAML(text, true)
	if err != nil {
		return nil, err
	}
	if len(values) == 0 {
		return nil, errors.New("expected one YAML document, got none")
	}
	return values[0], nil
}

func DecodeYAMLAll(text string) ([]any, error) {
	return decodeYAML(text, false)
}

type yamlBudget struct {
	values       int
	bytes        int
	documentLine int
}

func (b *yamlBudget) take(depth, size int) error {
	b.values++
	b.bytes += size
	if depth > maxDepth || b.values > maxValues || b.bytes > maxBytes {
		return errors.New("YAML document exceeds limits")
	}
	return nil
}

func (b *yamlBudget) takeBytes(size int) error {
	b.bytes += size
	if b.bytes > maxBytes {
		return errors.New("YAML document exceeds limits")
	}
	return nil
}

func decodeYAML(text string, single bool) ([]any, error) {
	if err := checkText(text); err != nil {
		return nil, err
	}
	decoder := yaml.NewDecoder(strings.NewReader(text))
	values := []any{}
	budget := &yamlBudget{}
	for {
		var node yaml.Node
		err := decoder.Decode(&node)
		if err == io.EOF {
			return values, nil
		}
		if err != nil {
			if match := yamlErrorLine.FindStringSubmatch(err.Error()); match != nil {
				return nil, fmt.Errorf("invalid YAML syntax at line %s", match[1])
			}
			return nil, errors.New("invalid YAML syntax")
		}
		if single && len(values) != 0 {
			return nil, errors.New("expected one YAML document, got more than one")
		}
		budget.documentLine = node.Line
		value, err := yamlValue(&node, 0, budget, map[*yaml.Node]bool{})
		if err != nil {
			return nil, fmt.Errorf("YAML document %d: %w", len(values)+1, err)
		}
		values = append(values, value)
	}
}

func yamlValue(node *yaml.Node, depth int, budget *yamlBudget, active map[*yaml.Node]bool) (
	any, error,
) {
	if err := budget.take(depth, len(node.Value)); err != nil {
		return nil, err
	}
	if active[node] {
		return nil, yamlNodeError(node, "aliases must not form cycles")
	}
	active[node] = true
	defer delete(active, node)
	switch node.Kind {
	case yaml.DocumentNode:
		if len(node.Content) != 1 {
			return nil, yamlNodeError(node, "expected a document value")
		}
		return yamlValue(node.Content[0], depth, budget, active)
	case yaml.AliasNode:
		if node.Alias == nil {
			return nil, yamlNodeError(node, "invalid alias")
		}
		if node.Alias.Line < budget.documentLine {
			return nil, yamlNodeError(node, "alias refers to another document")
		}
		return yamlValue(node.Alias, depth+1, budget, active)
	case yaml.ScalarNode:
		value, err := yamlScalar(node)
		if err != nil {
			return nil, yamlNodeError(node, err.Error())
		}
		return value, nil
	case yaml.SequenceNode:
		if node.Tag != "!!seq" {
			return nil, yamlNodeError(node, "unsupported sequence tag")
		}
		values := make([]any, len(node.Content))
		for i, child := range node.Content {
			value, err := yamlValue(child, depth+1, budget, active)
			if err != nil {
				return nil, err
			}
			values[i] = value
		}
		return values, nil
	case yaml.MappingNode:
		if node.Tag != "!!map" {
			return nil, yamlNodeError(node, "unsupported mapping tag")
		}
		values := make(map[string]any, len(node.Content)/2)
		for i := 0; i < len(node.Content); i += 2 {
			key, err := yamlValue(node.Content[i], depth+1, budget, active)
			if err != nil {
				return nil, err
			}
			name, ok := key.(string)
			if !ok {
				return nil, yamlNodeError(node.Content[i], "mapping keys must be strings")
			}
			if _, exists := values[name]; exists {
				return nil, yamlNodeError(node.Content[i], "duplicate mapping key")
			}
			value, err := yamlValue(node.Content[i+1], depth+1, budget, active)
			if err != nil {
				return nil, err
			}
			values[name] = value
		}
		return values, nil
	}
	return nil, yamlNodeError(node, "unsupported YAML value")
}

func yamlScalar(node *yaml.Node) (any, error) {
	text := node.Value
	tag := node.Tag
	if node.Style&yaml.TaggedStyle == 0 {
		if node.Style != 0 {
			return text, nil
		}
		tag = yamlScalarTag(text)
	}
	switch tag {
	case "!!str":
		return text, nil
	case "!!null":
		if yamlScalarTag(text) == "!!null" {
			return nil, nil
		}
	case "!!bool":
		if yamlScalarTag(text) == "!!bool" {
			return strings.EqualFold(text, "true"), nil
		}
	case "!!int":
		if integerPattern.MatchString(text) {
			if text == "-0" {
				return math.Copysign(0, -1), nil
			}
			return parseInteger(text)
		}
	case "!!float":
		if floatPattern.MatchString(text) {
			return parseFloat(text)
		}
	}
	return nil, errors.New("unsupported scalar tag or value")
}

func yamlScalarTag(text string) string {
	switch text {
	case "", "~", "null", "Null", "NULL":
		return "!!null"
	case "true", "True", "TRUE", "false", "False", "FALSE":
		return "!!bool"
	case ".inf", ".Inf", ".INF", "+.inf", "+.Inf", "+.INF",
		"-.inf", "-.Inf", "-.INF", ".nan", ".NaN", ".NAN":
		return "!!float"
	}
	if integerPattern.MatchString(text) {
		return "!!int"
	}
	if floatPattern.MatchString(text) {
		return "!!float"
	}
	return "!!str"
}

func yamlNodeError(node *yaml.Node, message string) error {
	return fmt.Errorf("line %d, column %d: %s", node.Line, node.Column, message)
}

type activeYAMLContainer struct {
	isSlice bool
	ptr     uintptr
	length  int
}

func EncodeYAML(value any) (string, error) {
	node, err := encodeYAMLNode(value, 0, &yamlBudget{}, map[activeYAMLContainer]bool{})
	if err != nil {
		return "", err
	}
	var out strings.Builder
	encoder := yaml.NewEncoder(&out)
	encoder.SetIndent(2)
	if err := encoder.Encode(node); err != nil {
		return "", errors.New("cannot encode YAML document")
	}
	if err := encoder.Close(); err != nil {
		return "", err
	}
	if out.Len() > maxBytes {
		return "", errors.New("YAML document exceeds size limit")
	}
	return out.String(), nil
}

func encodeYAMLNode(
	value any,
	depth int,
	budget *yamlBudget,
	active map[activeYAMLContainer]bool,
) (*yaml.Node, error) {
	if err := budget.take(depth, 0); err != nil {
		return nil, err
	}
	node := &yaml.Node{Kind: yaml.ScalarNode}
	switch v := value.(type) {
	case nil:
		node.Tag, node.Value = "!!null", "null"
	case bool:
		node.Tag, node.Value = "!!bool", strconv.FormatBool(v)
	case int64:
		node.Tag, node.Value = "!!int", strconv.FormatInt(v, 10)
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, errors.New("YAML requires finite numbers")
		}
		node.Tag, node.Value = "!!float", strconv.FormatFloat(v, 'g', -1, 64)
		if !strings.ContainsAny(node.Value, ".eE") {
			node.Value += ".0"
		}
	case string:
		if err := checkText(v); err != nil {
			return nil, err
		}
		if err := budget.takeBytes(len(v)); err != nil {
			return nil, err
		}
		node.Tag, node.Value = "!!str", v
		if shouldQuoteYAMLString(v) {
			node.Style = yaml.DoubleQuotedStyle
		}
	case map[string]any, []any:
		var key activeYAMLContainer
		track := false
		switch c := v.(type) {
		case map[string]any:
			if len(c) > 0 {
				key = activeYAMLContainer{ptr: reflect.ValueOf(c).Pointer()}
				track = true
			}
		case []any:
			if len(c) > 0 {
				key = activeYAMLContainer{
					isSlice: true,
					ptr:     reflect.ValueOf(c).Pointer(),
					length:  len(c),
				}
				track = true
			}
		}
		if track {
			if active[key] {
				return nil, errors.New("YAML values must not contain cycles")
			}
			active[key] = true
			defer delete(active, key)
		}
		if values, ok := v.(map[string]any); ok {
			node.Kind, node.Tag = yaml.MappingNode, "!!map"
			keys := make([]string, 0, len(values))
			for key := range values {
				keys = append(keys, key)
			}
			slices.Sort(keys)
			for _, key := range keys {
				keyNode, err := encodeYAMLNode(key, depth+1, budget, active)
				if err != nil {
					return nil, err
				}
				valueNode, err := encodeYAMLNode(values[key], depth+1, budget, active)
				if err != nil {
					return nil, err
				}
				node.Content = append(node.Content, keyNode, valueNode)
			}
		} else {
			node.Kind, node.Tag = yaml.SequenceNode, "!!seq"
			for _, item := range v.([]any) {
				child, err := encodeYAMLNode(item, depth+1, budget, active)
				if err != nil {
					return nil, err
				}
				node.Content = append(node.Content, child)
			}
		}
	default:
		return nil, errors.New("unsupported YAML value type")
	}
	return node, nil
}

func shouldQuoteYAMLString(v string) bool {
	if yamlScalarTag(v) != "!!str" {
		return true
	}
	return strings.ContainsAny(v, "\t\u2028\u2029")
}
