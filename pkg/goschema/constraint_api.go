package goschema

import (
	"github.com/cloudboss/unobin/pkg/constraint"
	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/libraryapi"
	"github.com/cloudboss/unobin/pkg/runtime"
)

func (c *analysisContext) checkDocumentConstraintAPI(specs []lang.ConstraintSpec) {
	entries, _ := lang.ParseSpecs(specs)
	for _, entry := range entries {
		expressions := []lang.Expr{entry.When, entry.Require}
		for _, level := range entry.Levels {
			expressions = append(expressions, level.In)
		}
		for _, expression := range expressions {
			if !usesDocumentAPI(expression) {
				continue
			}
			required := requiredConfigurationAPI(findPackageFunc(c.root.files, "Library"))
			if err := libraryapi.RequireCapability(required, "1.2",
				"document conversion and YAML format constraints"); err != nil {
				c.errs = append(c.errs, err)
			}
			return
		}
	}
}

func usesDocumentAPI(expression lang.Expr) bool {
	found := false
	visit := func(call *lang.Call, _ lang.ScanContext) lang.ScanDecision {
		if call.Library == nil || call.Library.Name != lang.CoreNamespace {
			return lang.ScanContinue
		}
		switch call.Func.Name {
		case "to-yaml", "from-json", "from-yaml", "from-yaml-all":
			found = true
		case "is-format":
			if len(call.Args) == 2 {
				value, err := runtime.Eval(call.Args[1], &runtime.EvalContext{})
				format, ok := value.(string)
				found = err == nil && ok && format == constraint.FormatYAML
			}
		}
		if found {
			return lang.ScanStop
		}
		return lang.ScanContinue
	}
	lang.ScanExpr(expression, lang.ScanCallbacks{Call: visit})
	return found
}
