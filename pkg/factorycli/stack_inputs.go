package factorycli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strings"

	"github.com/cloudboss/unobin/pkg/diagnostic"
	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
	"github.com/cloudboss/unobin/pkg/runtime"
)

func buildInputs(
	config *parsedStack,
	configPath string,
	parsed *parsedFactory,
	libs map[string]*runtime.Library,
	libraryConfigSchemas map[string]runtime.LibraryConfigSchema,
) (map[string]any, error) {
	decl := parsed.inputBlock()
	constraints := parsed.constraints()
	inputs, err := loadStackInputs(config, configPath)
	if err != nil {
		return nil, err
	}
	if err := fillMissingEnvInputs(inputs, decl); err != nil {
		return nil, err
	}
	validated, errs := lang.ValidateInputsWithLibraryConfigs(
		decl,
		inputs,
		defaultEval,
		libraryConfigInputResolver(parsed.syntaxBody, libs, libraryConfigSchemas),
	)
	if errs.Len() > 0 {
		return nil, errs.Err()
	}
	if err := checkLibraryConfigInputConstraints(
		decl,
		validated,
		parsed.syntaxBody,
		libs,
		libraryConfigSchemas,
	); err != nil {
		return nil, err
	}
	cerrs := lang.CheckConstraints(constraints, validated,
		predicateEval(validated, libs), lang.DisplayRooted)
	if cerrs.Len() > 0 {
		return nil, cerrs.Err()
	}
	return validated, nil
}

func checkLibraryConfigInputConstraints(
	decl *lang.ObjectLit,
	values map[string]any,
	body *syntax.FactoryBody,
	libs map[string]*runtime.Library,
	libraryConfigSchemas map[string]runtime.LibraryConfigSchema,
) error {
	resolve := libraryConfigInputResolver(body, libs, libraryConfigSchemas)
	for _, field := range libraryConfigInputFields(decl) {
		schema, ok := resolve(field.path)
		if !ok || len(schema.Constraints) == 0 {
			continue
		}
		value, ok := values[field.name].(map[string]any)
		if !ok {
			continue
		}
		entries, perr := lang.ParseSpecs(schema.Constraints)
		if perr.Len() > 0 {
			return diagnostic.Context(fmt.Sprintf("input %q", field.name), perr.Err())
		}
		errs := lang.CheckConstraintEntries(
			entries,
			value,
			predicateEval(value, libs),
			lang.DisplayRooted,
		)
		if errs.Len() > 0 {
			return diagnostic.Context(fmt.Sprintf("input %q", field.name), errs.Err())
		}
	}
	return nil
}

type libraryConfigInputField struct {
	name string
	path string
}

func libraryConfigInputFields(decl *lang.ObjectLit) []libraryConfigInputField {
	if decl == nil {
		return nil
	}
	var out []libraryConfigInputField
	for _, field := range decl.Fields {
		if field.Key.Kind != lang.FieldIdent || field.Key.IsMeta() {
			continue
		}
		path, ok := libraryConfigInputPath(field.Value)
		if !ok {
			continue
		}
		out = append(out, libraryConfigInputField{name: field.Key.Name, path: path})
	}
	return out
}

func libraryConfigInputPath(expr lang.Expr) (string, bool) {
	obj, ok := expr.(*lang.ObjectLit)
	if !ok {
		return "", false
	}
	for _, field := range obj.Fields {
		if field.Key.Kind != lang.FieldIdent || field.Key.Name != "type" {
			continue
		}
		typeExpr := field.Value
		if opt, ok := typeExpr.(*lang.TypeOptional); ok {
			typeExpr = opt.Elem
		}
		lib, ok := typeExpr.(*lang.TypeLibraryConfig)
		if !ok || lib.Path == nil {
			return "", false
		}
		return lib.Path.Value, true
	}
	return "", false
}

// defaultEval reduces an input declaration default expression to a Go
// value. The empty EvalContext means defaults can use literals,
// arithmetic, and built-in calls but not address roots like input.X
// (which would be circular at default-application time anyway).
func defaultEval(e lang.Expr) (any, error) {
	return runtime.Eval(e, &runtime.EvalContext{})
}

// predicateEval reduces a constraint's `when:` or `require:` expression
// against the validated inputs, so a predicate can read input.X for any
// declared input, call functions from the factory's imported libraries,
// and read a field under an unset nested input as null.
func predicateEval(
	values map[string]any, libs map[string]*runtime.Library,
) lang.ConstraintEvalFunc {
	return func(e lang.Expr, binds []lang.EachBinding) (any, error) {
		ctx := &runtime.EvalContext{Inputs: values, Libraries: libs, MissingAsNull: true}
		for _, b := range binds {
			if ctx.Each == nil {
				ctx.Each = map[string]lang.EachValue{}
			}
			ctx.Each[b.Name] = lang.EachValue{Key: b.Key, Value: b.Value}
		}
		return runtime.Eval(e, ctx)
	}
}

// loadParallelism extracts the `parallelism: N` top-level field from
// a pre-parsed stack file. Zero is returned when the file omits the field
// or when config is nil, signaling the runtime should pick its default.
func loadParallelism(config *parsedStack, path string) (int, error) {
	stack := stackFile(config)
	if stack == nil || stack.Parallelism == nil {
		return 0, nil
	}
	val, err := runtime.Eval(stack.Parallelism, stackEvalContext(config))
	if err != nil {
		return 0, diagnostic.Context(fmt.Sprintf(
			"stack file %s: parallelism", path,
		), err)
	}
	n, ok := val.(int64)
	if !ok {
		return 0, fmt.Errorf(
			"stack file %s: parallelism: want a positive integer, got %s",
			path, lang.TypeMessage(val))
	}
	if n < 1 {
		return 0, fmt.Errorf(
			"stack file %s: parallelism: want a positive integer, got %d",
			path, n)
	}
	return int(n), nil
}

// loadStackInputs extracts the `factory.inputs:` block from a
// pre-parsed stack file. A nil stack file returns an empty map with no error.
func loadStackInputs(config *parsedStack, path string) (map[string]any, error) {
	stack := stackFile(config)
	if stack == nil || stack.Factory == nil || stack.Factory.Inputs == nil {
		return map[string]any{}, nil
	}
	val, err := runtime.Eval(stack.Factory.Inputs, stackEvalContext(config))
	if err != nil {
		return nil, diagnostic.Context(fmt.Sprintf("stack file %s", path), err)
	}
	out, ok := val.(map[string]any)
	if !ok {
		return nil, fmt.Errorf(
			"stack file %s: `factory.inputs:` evaluated to %T, want map", path, val)
	}
	return out, nil
}

// fillMissingEnvInputs reads UB_INPUT_<name> environment variables and writes
// them into inputs only when the stack file omitted the matching name.
func fillMissingEnvInputs(inputs map[string]any, decl *lang.ObjectLit) error {
	declared := envInputDecls(decl)
	for _, env := range os.Environ() {
		if !strings.HasPrefix(env, EnvVarPrefix) {
			continue
		}
		eq := strings.IndexByte(env, '=')
		if eq < 0 {
			continue
		}
		name := strings.ReplaceAll(env[len(EnvVarPrefix):eq], "_", "-")
		if name == "" {
			continue
		}
		if _, ok := inputs[name]; ok {
			continue
		}
		typ, ok := declared[name]
		if !ok {
			inputs[name] = parseEnvValue(env[eq+1:])
			continue
		}
		value, err := parseEnvValueAs(env[eq+1:], typ)
		if err != nil {
			return diagnostic.Context(env[:eq], err)
		}
		inputs[name] = value
	}
	return nil
}

func envInputDecls(decl *lang.ObjectLit) map[string]lang.TypeExpr {
	if decl == nil {
		return nil
	}
	out := map[string]lang.TypeExpr{}
	for _, fld := range decl.Fields {
		if fld.Key.Kind != lang.FieldIdent || fld.Key.IsMeta() {
			continue
		}
		obj, ok := fld.Value.(*lang.ObjectLit)
		if !ok {
			continue
		}
		if typ := envInputDeclType(obj); typ != nil {
			out[fld.Key.Name] = typ
		}
	}
	return out
}

func envInputDeclType(decl *lang.ObjectLit) lang.TypeExpr {
	for _, fld := range decl.Fields {
		if fld.Key.Kind != lang.FieldIdent || fld.Key.Name != "type" {
			continue
		}
		typ, _ := fld.Value.(lang.TypeExpr)
		return typ
	}
	return nil
}

func parseEnvValueAs(raw string, typ lang.TypeExpr) (any, error) {
	if opt, ok := typ.(*lang.TypeOptional); ok {
		if value, ok := parseEnvValueLiteral(raw); ok && value == nil {
			return nil, nil
		}
		return parseEnvValueAs(raw, opt.Elem)
	}
	if atom, ok := typ.(*lang.TypeAtomic); ok {
		switch atom.Name {
		case "string":
			return raw, nil
		case "opaque":
			return parseEnvValue(raw), nil
		}
	}
	value, ok := parseEnvValueLiteral(raw)
	if !ok {
		value = raw
	}
	if !envValueMatchesType(value, typ) {
		typeText, err := lang.FormatTypeExpr(typ)
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("expected %s, got %s", typeText, lang.TypeMessage(value))
	}
	return value, nil
}

func parseEnvValue(raw string) any {
	if v, ok := parseEnvValueLiteral(raw); ok {
		return v
	}
	return raw
}

func parseEnvValueLiteral(raw string) (any, bool) {
	if v, ok := parseUBValue(raw); ok {
		return v, true
	}
	return parseJSONValue(raw)
}

func envValueMatchesType(value any, typ lang.TypeExpr) bool {
	switch tt := typ.(type) {
	case *lang.TypeOptional:
		return value == nil || envValueMatchesType(value, tt.Elem)
	case *lang.TypeAtomic:
		switch tt.Name {
		case "opaque":
			return true
		case "string":
			_, ok := value.(string)
			return ok
		case "integer":
			_, ok := value.(int64)
			return ok
		case "number":
			switch value.(type) {
			case int64, float64:
				return true
			}
			return false
		case "boolean":
			_, ok := value.(bool)
			return ok
		case "null":
			return value == nil
		}
	case *lang.TypeList, *lang.TypeTuple:
		_, ok := value.([]any)
		return ok
	case *lang.TypeMap, *lang.TypeObject, *lang.TypeLibraryConfig:
		_, ok := value.(map[string]any)
		return ok
	}
	return true
}

func parseUBValue(raw string) (any, bool) {
	f, err := lang.ParseSource("env", []byte("v: "+raw+"\n"))
	if err != nil || f.Body == nil || len(f.Body.Fields) != 1 {
		return nil, false
	}
	val, err := runtime.Eval(f.Body.Fields[0].Value, &runtime.EvalContext{})
	if err != nil {
		return nil, false
	}
	return val, true
}

func parseJSONValue(raw string) (any, bool) {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, false
	}
	return normalizeJSONNumbers(v)
}

func normalizeJSONNumbers(v any) (any, bool) {
	switch x := v.(type) {
	case json.Number:
		text := x.String()
		if text != "-0" && !strings.ContainsAny(text, ".eE") {
			if i, err := x.Int64(); err == nil {
				return i, true
			}
		}
		f, err := x.Float64()
		if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
			return nil, false
		}
		return f, true
	case []any:
		for i, e := range x {
			normalized, ok := normalizeJSONNumbers(e)
			if !ok {
				return nil, false
			}
			x[i] = normalized
		}
		return x, true
	case map[string]any:
		for k, e := range x {
			normalized, ok := normalizeJSONNumbers(e)
			if !ok {
				return nil, false
			}
			x[k] = normalized
		}
		return x, true
	}
	return v, true
}
