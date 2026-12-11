// Package goschema reads a Go library's source to learn the output
// schema of each registered resource, data source, and action. The
// dev CLI feeds the result into the reference checker so trailing
// field names in references like `resource.app.id` can be validated at
// compile time.
package goschema

import (
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"os"
	pathpkg "path"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/mod/modfile"

	"github.com/cloudboss/unobin/pkg/encoding/ub"
	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/libraryapi"
	"github.com/cloudboss/unobin/pkg/runtime"
	"github.com/cloudboss/unobin/pkg/sdk/cfg"
	"github.com/cloudboss/unobin/pkg/typecheck"
)

// Analysis is the complete Go library source analysis.
type Analysis struct {
	Schema   *runtime.LibrarySchema
	Index    *SourceIndex
	Warnings []string
}

// Analyze reads a Go library's source and returns its schema facts and locations.
func Analyze(dir string, extra ...ModuleRoot) (*Analysis, error) {
	ctx, err := newAnalysisContext(dir, extra...)
	if err != nil {
		return nil, err
	}
	return ctx.run(true)
}

// Read parses the Go library rooted at dir and returns its schema
// plus any warnings: registered types whose sibling Output struct
// could not be located, and constraints whose pieces could not be
// extracted from source. Returns an error when no `Library()`
// function is found in dir's root package, or when the directory
// cannot be read. extra lists further module roots the walker may
// read source from when a referenced type lives outside the
// library's own module.
func Read(dir string, extra ...ModuleRoot) (*runtime.LibrarySchema, []string, error) {
	ctx, err := newAnalysisContext(dir, extra...)
	if err != nil {
		return nil, nil, err
	}
	analysis, err := ctx.run(false)
	if err != nil {
		if analysis == nil {
			return nil, nil, err
		}
		return analysis.Schema, analysis.Warnings, err
	}
	return analysis.Schema, analysis.Warnings, nil
}

// ReadLibraryConfiguration parses a package's LibraryConfiguration entry point.
func ReadLibraryConfiguration(
	dir string,
	extra ...ModuleRoot,
) (*runtime.LibrarySchema, []string, error) {
	ctx, err := newAnalysisContext(dir, extra...)
	if err != nil {
		return nil, nil, err
	}
	fn := findPackageFunc(ctx.root.files, "LibraryConfiguration")
	if fn == nil {
		return nil, nil, fmt.Errorf("no LibraryConfiguration() function in %s", dir)
	}
	schema, err := ctx.readLibraryConfigurationSchema(fn)
	if err != nil {
		return schema, slices.Clone(ctx.warnings), err
	}
	if err := ctx.checkForwardedConfigurations(); err != nil {
		return nil, slices.Clone(ctx.warnings), err
	}
	return schema, slices.Clone(ctx.warnings), nil
}

type analysisContext struct {
	dir                   string
	roots                 []ModuleRoot
	root                  *indexedPackage
	packages              map[string]*indexedPackage
	configurationPackages map[string]*indexedPackage
	importNames           map[string]string
	warnings              []string
	errs                  []error
}

func newAnalysisContext(dir string, extra ...ModuleRoot) (*analysisContext, error) {
	root, importPath := packageModuleRoot(dir)
	roots := make([]ModuleRoot, 0, 1+len(extra))
	roots = append(roots, root)
	roots = append(roots, extra...)
	importNames := map[string]string{}
	rootPkg, err := parseIndexedPackageDirWithCache(dir, importPath, importNames, roots...)
	if err != nil {
		return nil, err
	}
	packages := map[string]*indexedPackage{}
	if rootPkg.importPath != "" {
		packages[rootPkg.importPath] = rootPkg
	}
	return &analysisContext{
		dir:                   dir,
		roots:                 roots,
		root:                  rootPkg,
		packages:              packages,
		configurationPackages: map[string]*indexedPackage{},
		importNames:           importNames,
	}, nil
}

func (c *analysisContext) run(includeIndex bool) (*Analysis, error) {
	libraryFunc := findModuleFunc(c.root.files)
	if libraryFunc == nil {
		return nil, fmt.Errorf("no Library() function in %s", c.dir)
	}
	schema, err := c.readSchema(libraryFunc)
	if err != nil {
		return &Analysis{Warnings: slices.Clone(c.warnings)}, err
	}
	if err := c.checkForwardedConfigurations(); err != nil {
		return &Analysis{Warnings: slices.Clone(c.warnings)}, err
	}
	if !includeIndex {
		return &Analysis{
			Schema:   schema,
			Warnings: slices.Clone(c.warnings),
		}, nil
	}
	index, err := c.buildSourceIndex(libraryFunc)
	if err != nil {
		return &Analysis{Schema: schema, Warnings: slices.Clone(c.warnings)}, err
	}
	return &Analysis{
		Schema:   schema,
		Index:    index,
		Warnings: slices.Clone(c.warnings),
	}, nil
}

func (c *analysisContext) readSchema(
	libraryFunc *ast.FuncDecl,
) (*runtime.LibrarySchema, error) {
	schema := &runtime.LibrarySchema{
		Resources:   map[string]*runtime.TypeSchema{},
		DataSources: map[string]*runtime.TypeSchema{},
		Actions:     map[string]*runtime.TypeSchema{},
		Functions:   map[string]typecheck.FuncSig{},
	}

	for _, reg := range extractRegistrations(libraryFunc) {
		kind := registrationKindLabel(reg.Field)
		w := c.newWalker()
		w.subject = fmt.Sprintf("%s %q input", kind, reg.Name)
		inputFields, sensitiveIn := w.lookupObjectFields(reg.InputRef)
		inputsOpen := w.referenceOpen(reg.InputRef)
		w = c.newWalker()
		w.subject = fmt.Sprintf("%s %q output", kind, reg.Name)
		outputs, sensitiveOut := w.lookupFields(reg.OutputRef)
		outputsOpen := w.referenceOpen(reg.OutputRef)
		if outputs == nil {
			c.warnings = append(c.warnings, fmt.Sprintf(
				"%s %q: %s not found in reachable source",
				registrationKindLabel(reg.Field), reg.Name, reg.OutputRef))
		}
		w = c.newWalker()
		constraints := w.lookupConstraints(reg.InputRef)
		c.checkDocumentConstraintAPI(constraints)
		w = c.newWalker()
		defaultSpecs := w.lookupDefaults(reg.InputRef)
		markDefaultedFields(inputFields, defaultSpecs)
		ts := &runtime.TypeSchema{
			InputsOpen:       inputsOpen,
			OutputsOpen:      outputsOpen,
			Inputs:           objectFieldsToMap(inputFields),
			Outputs:          outputs,
			SensitiveInputs:  slices.Sorted(maps.Keys(sensitiveIn)),
			SensitiveOutputs: slices.Sorted(maps.Keys(sensitiveOut)),
			Constraints:      constraints,
			Defaults:         defaultSpecs,
		}
		switch reg.Field {
		case "Resources":
			schema.Resources[reg.Name] = ts
		case "DataSources":
			schema.DataSources[reg.Name] = ts
		case "Actions":
			schema.Actions[reg.Name] = ts
		}
	}
	if ref, init, found, ok := extractConfigurationRef(
		libraryFunc,
		c.root,
		c.loadConfigurationPackage,
	); found {
		schema.HasConfiguration = true
		if !ok {
			c.warnings = append(c.warnings,
				"library configuration: cannot read the struct behind New from source "+
					"(write `New: func() any { return &T{} }`), so configuration fields "+
					"are unchecked")
		} else {
			c.fillConfigurationSchema(schema, ref, init, "library configuration")
		}
	}
	if err := c.checkLibraryConfigurationMatch(schema); err != nil {
		return nil, err
	}
	groups := []map[string]*runtime.TypeSchema{schema.Resources, schema.DataSources, schema.Actions}
	for _, group := range groups {
		for _, ts := range group {
			if ts.InputsOpen || ts.OutputsOpen || containsOpen(ts.Inputs) || containsOpen(ts.Outputs) {
				c.requireOpenAPI()
			}
		}
	}
	if schema.ConfigurationOpen || containsOpen(schema.Configuration) {
		c.requireOpenAPI()
	}
	maps.Copy(schema.Functions, extractFunctions(libraryFunc, c.root.files, &c.errs))
	if len(c.errs) > 0 {
		return nil, errors.Join(c.errs...)
	}
	return schema, nil
}

func (c *analysisContext) readRegisteredConfigurationSchema() (*runtime.LibrarySchema, error) {
	fn := findPackageFunc(c.root.files, "Library")
	if fn == nil {
		return nil, fmt.Errorf("no Library() function in %s", c.dir)
	}
	ref, init, found, ok := extractConfigurationRef(fn, c.root, c.loadConfigurationPackage)
	if !found || !ok {
		return nil, fmt.Errorf("Library().Configuration is missing or unreadable")
	}
	schema := &runtime.LibrarySchema{HasConfiguration: true}
	if !c.fillConfigurationSchema(schema, ref, init, "Library().Configuration") {
		return nil, fmt.Errorf("Library().Configuration: %s not found in reachable source", ref)
	}
	if len(c.errs) > 0 {
		return nil, errors.Join(c.errs...)
	}
	return schema, nil
}

func (c *analysisContext) readLibraryConfigurationSchema(
	fn *ast.FuncDecl,
) (*runtime.LibrarySchema, error) {
	schema := &runtime.LibrarySchema{
		Resources:        map[string]*runtime.TypeSchema{},
		DataSources:      map[string]*runtime.TypeSchema{},
		Actions:          map[string]*runtime.TypeSchema{},
		Functions:        map[string]typecheck.FuncSig{},
		HasConfiguration: true,
	}
	ref, init, found, ok := extractLibraryConfigurationRef(
		fn,
		c.root,
		c.loadConfigurationPackage,
	)
	if !found || !ok {
		return schema, fmt.Errorf(
			"LibraryConfiguration(): cannot read the struct behind New from source")
	}
	if !c.fillConfigurationSchema(schema, ref, init, "library configuration") {
		return schema, fmt.Errorf(
			"LibraryConfiguration(): %s not found in reachable source", ref)
	}
	if len(c.errs) > 0 {
		return nil, errors.Join(c.errs...)
	}
	registered, err := c.readRegisteredConfigurationSchema()
	if err != nil {
		return nil, err
	}
	if schema.ConfigurationIdentity != registered.ConfigurationIdentity ||
		schema.ConfigurationDigest != registered.ConfigurationDigest {
		return nil, fmt.Errorf("LibraryConfiguration() disagrees with Library().Configuration")
	}
	return schema, nil
}

func (c *analysisContext) checkLibraryConfigurationMatch(
	schema *runtime.LibrarySchema,
) error {
	fn := findPackageFunc(c.root.files, "LibraryConfiguration")
	if fn == nil {
		return nil
	}
	if schema == nil || !schema.HasConfiguration ||
		(schema.ConfigurationFields == nil && !schema.ConfigurationEmpty) {
		return fmt.Errorf("Library().Configuration is missing or unreadable")
	}
	ref, init, found, ok := extractLibraryConfigurationRef(
		fn,
		c.root,
		c.loadConfigurationPackage,
	)
	if !found || !ok {
		return fmt.Errorf(
			"LibraryConfiguration(): cannot read the struct behind New from source")
	}
	other := &runtime.LibrarySchema{HasConfiguration: true}
	if !c.fillConfigurationSchema(other, ref, init, "LibraryConfiguration()") {
		return fmt.Errorf(
			"LibraryConfiguration(): %s not found in reachable source", ref)
	}
	if schema.ConfigurationIdentity == other.ConfigurationIdentity &&
		schema.ConfigurationDigest == other.ConfigurationDigest {
		return nil
	}
	return fmt.Errorf("LibraryConfiguration() disagrees with Library().Configuration")
}

func (c *analysisContext) fillConfigurationSchema(
	schema *runtime.LibrarySchema,
	ref typeRef,
	init *ast.CompositeLit,
	subject string,
) bool {
	w := c.newWalker()
	w.subject = subject
	w.configuration = true
	var nonpersistentPaths []string
	w.nonpersistentPaths = &nonpersistentPaths
	fields, defaults, _ := w.lookupConfigurationFields(ref, init)
	if fields == nil {
		c.warnings = append(c.warnings, fmt.Sprintf(
			"%s: %s not found in reachable source, so configuration fields are unchecked",
			subject, ref))
		return false
	}
	w = c.newWalker()
	w.configuration = true
	constraints := w.lookupConstraints(ref)
	c.checkDocumentConstraintAPI(constraints)
	schema.Configuration = objectFieldsToMap(fields)
	schema.ConfigurationFields = fields
	schema.ConfigurationDefaults = defaults
	schema.ConfigurationConstraints = constraints
	schema.ConfigurationIdentity = c.configurationIdentity(ref)
	schema.ConfigurationOpen = w.referenceOpen(ref)
	schema.ConfigurationEmpty = len(fields) == 0 && !schema.ConfigurationOpen
	if schema.ConfigurationOpen || containsOpen(schema.Configuration) {
		c.requireOpenAPI()
	}
	slices.Sort(nonpersistentPaths)
	schema.ConfigurationNonpersistentPaths = slices.Compact(nonpersistentPaths)
	if err := cfg.ValidateNonpersistentPaths(fields, schema.ConfigurationNonpersistentPaths); err != nil {
		c.errs = append(c.errs, err)
	}
	schema.ConfigurationDigest = cfg.DigestObjectView(
		schema.ConfigurationOpen, fields, defaults, constraints,
		schema.ConfigurationNonpersistentPaths...,
	)
	if len(nonpersistentPaths) > 0 {
		required := requiredConfigurationAPI(findPackageFunc(c.root.files, "Library"))
		if err := libraryapi.RequireCapability(required, "1.2", "nonpersistent configuration values"); err != nil {
			c.errs = append(c.errs, err)
		}
	}
	return true
}

func (c *analysisContext) configurationIdentity(ref typeRef) string {
	importPath := ref.ImportPath
	if importPath == "" {
		importPath = c.root.importPath
	}
	if ref.PkgAlias != "" {
		importPath = c.root.importPathFor(ref.PkgAlias, ref.Pos)
	}
	if importPath == "" {
		return ref.String()
	}
	return importPath + "." + ref.TypeName
}

func (c *analysisContext) newWalker() *walker {
	w := newWalker(c.roots, c.root, c.packages, &c.errs, &c.warnings)
	w.importNames = c.importNames
	return w
}

func (c *analysisContext) buildSourceIndex(libraryFunc *ast.FuncDecl) (*SourceIndex, error) {
	indexer := &sourceIndexer{
		roots:       c.roots,
		packages:    c.packages,
		importNames: c.importNames,
		root:        c.root,
	}
	return indexer.build(libraryFunc)
}

func (c *analysisContext) buildLibraryConfigurationSourceIndex(
	fn *ast.FuncDecl,
) (*SourceIndex, error) {
	indexer := &sourceIndexer{
		roots:       c.roots,
		packages:    c.packages,
		importNames: c.importNames,
		root:        c.root,
	}
	return indexer.buildLibraryConfiguration(fn)
}

func (c *analysisContext) loadImportedPackage(
	from *indexedPackage,
	alias string,
	pos token.Pos,
) (*indexedPackage, bool) {
	if from == nil {
		return nil, false
	}
	importPath := from.importPathFor(alias, pos)
	if importPath == "" {
		return nil, false
	}
	w := c.newWalker()
	_, ok := w.loadPackage(importPath)
	if !ok {
		return nil, false
	}
	return c.packages[importPath], true
}

func registrationKindLabel(field string) string {
	switch field {
	case "Resources":
		return "resource"
	case "DataSources":
		return "data source"
	case "Actions":
		return "action"
	}
	return field
}

// registration is one entry extracted from the Library() function's
// Resources, DataSources, or Actions map. Name is the kebab-case
// key. InputRef names the receiver type (the first type argument of
// MakeResource/MakeAction/MakeDataSource); OutputRef names the
// output struct (the second type argument). Each ref points to a
// type in the root package when PkgAlias is empty, or a subpackage
// otherwise.
type registration struct {
	Field     string // "Resources", "DataSources", "Actions"
	Name      string // kebab-case
	InputRef  typeRef
	OutputRef typeRef
}

type typeRef struct {
	PkgAlias   string
	ImportPath string
	TypeName   string
	Pos        token.Pos
}

// String renders the ref with a qualifier when the type lives in another
// package.
func (r typeRef) String() string {
	if r.PkgAlias != "" {
		return r.PkgAlias + "." + r.TypeName
	}
	if r.ImportPath != "" {
		return r.ImportPath + "." + r.TypeName
	}
	return r.TypeName
}

// ModuleRoot names a module's source on disk: Path is the module's
// import path and Dir is the directory holding its source. The walker
// resolves a selector into any root whose Path contains the selector's
// import path.
type ModuleRoot struct {
	Path string
	Dir  string
}

// walker holds the state needed to resolve a Go type expression into
// a typecheck.Type, including the cross-package recursion that follows
// selector types into other packages under the walker's module roots.
//
// Per-package fields (importPath, files, pkg) describe the
// package the walker is currently resolving inside. Cross-package
// recursion clones the walker via sub(), swapping these fields to
// point at the target package while keeping the shared fields
// (roots, packageCache, visiting) intact. visiting is keyed
// `<importPath>.<typeName>` so a recursive type that runs through
// two packages is still broken at re-entry.
type walker struct {
	configuration      bool
	nonpersistentPaths *[]string
	permissionPath     []string
	roots              []ModuleRoot
	packageCache       map[string]*indexedPackage
	importNames        map[string]string
	visiting           map[string]bool
	validatedStructs   map[*ast.StructType]bool
	errs               *[]error
	warns              *[]string

	// subject names what the walker is extracting for diagnostics, the
	// input type whose Constraints method is being read.
	subject string

	importPath string
	files      []*ast.File
	pkg        *indexedPackage
}

// newWalker positions a walker at the package being read. Packages under the
// module roots become readable through cross-package recursion.
func newWalker(
	roots []ModuleRoot,
	rootPkg *indexedPackage,
	cache map[string]*indexedPackage,
	errs *[]error,
	warns *[]string,
) *walker {
	if rootPkg.importPath != "" {
		cache[rootPkg.importPath] = rootPkg
	}
	return &walker{
		roots:            roots,
		packageCache:     cache,
		visiting:         map[string]bool{},
		validatedStructs: map[*ast.StructType]bool{},
		errs:             errs,
		warns:        warns,
		importPath:   rootPkg.importPath,
		files:        rootPkg.files,
		pkg:          rootPkg,
	}
}

// sub returns a walker positioned at the named package under one of
// the module roots, or nil when the import path lives outside every
// root or the package cannot be parsed. The shared maps (packageCache,
// visiting) are aliased into the returned walker so cycle detection
// and cache hits span the whole walk.
func (w *walker) sub(importPath string) *walker {
	files, ok := w.loadPackage(importPath)
	if !ok {
		return nil
	}
	cp := *w
	cp.importPath = importPath
	cp.files = files
	cp.pkg = w.packageCache[importPath]
	return &cp
}

// loadPackage returns the AST files for an import path under one of
// the module roots, parsing the directory lazily and caching the
// result. Imports outside every root return (nil, false).
func (w *walker) loadPackage(importPath string) ([]*ast.File, bool) {
	if pkg, ok := w.packageCache[importPath]; ok {
		return pkg.files, true
	}
	root, ok := w.rootFor(importPath)
	if !ok {
		return nil, false
	}
	rel := strings.TrimPrefix(strings.TrimPrefix(importPath, root.Path), "/")
	pkg, err := parseIndexedPackageWithContextAndCache(
		filepath.Join(root.Dir, rel), importPath, w.pkg.target, w.importNames, w.roots...)
	if err != nil {
		return nil, false
	}
	w.packageCache[importPath] = pkg
	return pkg.files, true
}

// rootFor finds the module root containing importPath, preferring the
// longest matching path so a nested module wins over one whose path
// contains it. A root matches when its path equals the import path or
// is a path-segment prefix of it.
func (w *walker) rootFor(importPath string) (ModuleRoot, bool) {
	var best ModuleRoot
	found := false
	for _, root := range w.roots {
		if root.Path == "" {
			continue
		}
		if importPath != root.Path && !strings.HasPrefix(importPath, root.Path+"/") {
			continue
		}
		if !found || len(root.Path) > len(best.Path) {
			best = root
			found = true
		}
	}
	return best, found
}

// lookupFields resolves a typeRef from a registration's type
// argument into the kebab-name to typecheck.Type map of the named
// struct's fields, plus a set of field names the library marked
// sensitive via a `ub:",sensitive"` struct tag. The walker's
// current position must be the library's root package; PkgAlias
// triggers a switch into the referenced subpackage.
func (w *walker) lookupFields(ref typeRef) (map[string]typecheck.Type, map[string]bool) {
	fields, sensitive := w.lookupObjectFields(ref)
	return objectFieldsToMap(fields), sensitive
}

func (w *walker) lookupObjectFields(ref typeRef) ([]typecheck.ObjectField, map[string]bool) {
	cw := w.walkerForRef(ref)
	if cw == nil {
		return nil, nil
	}
	return cw.objectFieldsFromPackage(ref.TypeName)
}

func (w *walker) walkerForRef(ref typeRef) *walker {
	importPath := ref.ImportPath
	if ref.PkgAlias != "" {
		importPath = w.importPathFor(ref.PkgAlias, ref.Pos)
		if importPath == "" {
			return nil
		}
	}
	if importPath == "" || importPath == w.importPath {
		return w
	}
	return w.sub(importPath)
}

// objectFieldsFromPackage finds the named type in the walker's current
// package files, follows aliases and named types across packages, and returns
// fields in declaration order with the set of fields marked sensitive.
func (w *walker) objectFieldsFromPackage(
	typeName string,
) ([]typecheck.ObjectField, map[string]bool) {

	cw, expression := w.resolveUnderlying(ast.NewIdent(typeName), map[string]bool{})
	st, ok := expression.(*ast.StructType)
	if !ok {
		return nil, nil
	}
	key := cw.importPath + "." + typeName
	if cw.visiting[key] {
		return nil, nil
	}
	cw.visiting[key] = true
	defer delete(cw.visiting, key)
	return cw.objectFieldsFromStruct(st)
}

// objectFieldsFromStruct walks one struct's fields in declaration order.
func (w *walker) objectFieldsFromStruct(
	st *ast.StructType,
) ([]typecheck.ObjectField, map[string]bool) {
	fields, sensitive, _ := w.objectFieldsAndOpenFromStruct(st)
	return fields, sensitive
}

func (w *walker) objectFieldsAndOpenFromStruct(
	st *ast.StructType,
) ([]typecheck.ObjectField, map[string]bool, bool) {
	if st.Fields == nil {
		return nil, nil, false
	}
	fields := []typecheck.ObjectField{}
	var sensitive map[string]bool
	open := w.eachStructField(st, func(kebab string, fld *ast.Field, isSensitive bool) {
		t := w.operationFieldType(kebab, fld)
		if t.ContainsUnknown() {
			w.addWarnf("field %s: Go type %s does not fully map to language types, "+
				"so reads of it are unchecked", kebab, types.ExprString(fld.Type))
		}
		fields = append(fields, objectField(kebab, t))
		if isSensitive {
			if sensitive == nil {
				sensitive = map[string]bool{}
			}
			sensitive[kebab] = true
		}
	})
	return fields, sensitive, open
}

func objectFieldsToMap(fields []typecheck.ObjectField) map[string]typecheck.Type {
	if fields == nil {
		return nil
	}
	out := make(map[string]typecheck.Type, len(fields))
	for _, field := range fields {
		t := field.Type
		if field.Optional {
			t = typecheck.TOptional(t)
		}
		out[field.Name] = t
	}
	return out
}

// eachStructField calls fn for every declared, unskipped field of st
// in declaration order, with the field's kebab input name and its
// sensitivity. A field declaring several names is visited once per
// name, in order. Unknown ub tag options are reported as errors here,
// once per field.
func (w *walker) eachStructField(
	st *ast.StructType, fn func(kebab string, fld *ast.Field, sensitive bool),
) bool {
	if st.Fields == nil {
		return false
	}
	open := w.structOpen(st)
	for _, fld := range st.Fields.List {
		names := exportedFieldNames(fld)
		if len(names) == 0 {
			continue
		}
		name, skip, isSensitive, unknown := parseUBFieldTag(fld.Tag)
		if skip {
			continue
		}
		if fieldUBTag(fld.Tag).AllowNonpersistent && !w.configuration && w.errs != nil {
			*w.errs = append(*w.errs,
				fmt.Errorf("allow-nonpersistent option is only valid on configuration fields"))
		}
		if len(unknown) > 0 && w.errs != nil {
			for _, opt := range unknown {
				*w.errs = append(*w.errs,
					fmt.Errorf("unknown ub option %q on field %s", opt, fieldLabel(fld)))
			}
		}
		for _, fieldName := range names {
			kebab := name
			if kebab == "" {
				kebab = lang.PascalToKebab(fieldName)
			}
			fn(kebab, fld, isSensitive)
		}
	}
	return open
}

func exportedFieldNames(fld *ast.Field) []string {
	if len(fld.Names) == 0 {
		if name := embeddedFieldName(fld.Type); name != "" && ast.IsExported(name) {
			return []string{name}
		}
		return nil
	}
	var out []string
	for _, fieldName := range fld.Names {
		if fieldName.IsExported() {
			out = append(out, fieldName.Name)
		}
	}
	return out
}

func embeddedFieldName(e ast.Expr) string {
	for {
		switch v := e.(type) {
		case *ast.ParenExpr:
			e = v.X
		case *ast.StarExpr:
			e = v.X
		case *ast.IndexExpr:
			e = v.X
		case *ast.IndexListExpr:
			e = v.X
		case *ast.Ident:
			return v.Name
		case *ast.SelectorExpr:
			return v.Sel.Name
		default:
			return ""
		}
	}
}

// typeFromAST converts a Go AST type expression to a typecheck.Type.
// Named struct types in the current package expand into Object
// types; selector types into sibling packages within the same
// library expand the same way via a sub-walker. Out-of-library types
// stay Unknown except for a small allowlist (time.Duration).
func (w *walker) typeFromAST(e ast.Expr) typecheck.Type {
	switch v := e.(type) {
	case *ast.ParenExpr:
		return w.typeFromAST(v.X)
	case *ast.Ident:
		if t, ok := primitiveFromName(v.Name); ok {
			return t
		}
		return w.namedTypeFromIdent(v.Name)
	case *ast.SelectorExpr:
		pkg, ok := identName(v.X)
		if !ok {
			return typecheck.TUnknown()
		}
		importPath := w.importPathFor(pkg, v.Pos())
		if importPath == "" {
			return typecheck.TUnknown()
		}
		if importPath == "time" && v.Sel.Name == "Duration" {
			return typecheck.TInteger()
		}
		if importPath == cfgPkgPath {
			if t, ok := cfgScalarType(v.Sel.Name); ok {
				return t
			}
			return typecheck.TUnknown()
		}
		sub := w.sub(importPath)
		if sub == nil {
			return typecheck.TUnknown()
		}
		return sub.namedTypeFromIdent(v.Sel.Name)
	case *ast.IndexExpr:
		return w.genericTypeFromAST(v.X, v.Index)
	case *ast.StarExpr:
		return typecheck.TOptional(w.typeFromAST(v.X))
	case *ast.ArrayType:
		if isByteSlice(v) {
			return typecheck.TBytes()
		}
		return typecheck.TList(w.collectionElementType(v.Elt))
	case *ast.MapType:
		_, key := w.resolveUnderlying(v.Key, map[string]bool{})
		keyID, ok := key.(*ast.Ident)
		if !ok || keyID.Name != "string" {
			return typecheck.TUnknown()
		}
		return typecheck.TMap(w.collectionElementType(v.Value))
	case *ast.InterfaceType:
		if w.emptyInterface(v, map[string]bool{}) {
			return typecheck.TOpaque()
		}
		return typecheck.TUnknown()
	case *ast.StructType:
		fields, _, open := w.objectFieldsAndOpenFromStruct(v)
		return typecheck.Type{Kind: typecheck.Object, Fields: fields, Open: open}
	}
	return typecheck.TUnknown()
}

// cfgPkgPath is the import path of the SDK's configuration value
// types. Struct fields of these types map directly to language types,
// unlike other out-of-library types, which stay Unknown.
const cfgPkgPath = "github.com/cloudboss/unobin/pkg/sdk/cfg"

// cfgScalarType maps a named scalar type in the cfg package to its
// language type. List, Map, and Object are generic and resolve in
// genericTypeFromAST, where the type argument is in hand.
func cfgScalarType(name string) (typecheck.Type, bool) {
	switch name {
	case "String":
		return typecheck.TString(), true
	case "Integer":
		return typecheck.TInteger(), true
	case "Number":
		return typecheck.TNumber(), true
	case "Boolean":
		return typecheck.TBoolean(), true
	case "Null":
		return typecheck.TNull(), true
	case "Any":
		return typecheck.TOpaque(), true
	}
	return typecheck.Type{}, false
}

// genericTypeFromAST maps a generic instantiation like cfg.List[T].
// Only the cfg package's containers are known: List and Map take
// their element type from the type argument, and Object stands for
// the argument struct itself. Anything else stays Unknown.
func (w *walker) genericTypeFromAST(fn ast.Expr, arg ast.Expr) typecheck.Type {
	sel, ok := fn.(*ast.SelectorExpr)
	if !ok {
		return typecheck.TUnknown()
	}
	pkg, ok := identName(sel.X)
	if !ok || w.importPathFor(pkg, sel.Pos()) != cfgPkgPath {
		return typecheck.TUnknown()
	}
	switch sel.Sel.Name {
	case "List":
		return typecheck.TList(w.collectionElementType(arg))
	case "Map":
		return typecheck.TMap(w.collectionElementType(arg))
	case "Object":
		return w.typeFromAST(arg)
	}
	return typecheck.TUnknown()
}

func primitiveFromName(name string) (typecheck.Type, bool) {
	switch name {
	case "string":
		return typecheck.TString(), true
	case "bool":
		return typecheck.TBoolean(), true
	case "int", "int8", "int16", "int32", "int64",
		"uint", "uint8", "uint16", "uint32", "uint64", "byte", "rune":
		return typecheck.TInteger(), true
	case "float32", "float64":
		return typecheck.TNumber(), true
	case "any":
		return typecheck.TOpaque(), true
	}
	return typecheck.Type{}, false
}

// namedTypeFromIdent resolves an identifier that names a type in the
// walker's current package. Aliases and defined-but-not-struct
// types delegate to their underlying type. Struct definitions
// become Object types with each field recursively expanded; the
// visiting set, keyed by `<importPath>.<typeName>`, guards against
// cycles across packages.
func (w *walker) namedTypeFromIdent(name string) typecheck.Type {
	key := w.importPath + "." + name
	if w.visiting[key] {
		return typecheck.TUnknown()
	}
	spec := findTypeSpec(w.files, name)
	if spec == nil {
		return typecheck.TUnknown()
	}
	w.visiting[key] = true
	defer delete(w.visiting, key)
	if spec.Assign != token.NoPos {
		return w.typeFromAST(spec.Type)
	}
	st, ok := spec.Type.(*ast.StructType)
	if !ok {
		return w.typeFromAST(spec.Type)
	}
	var out []typecheck.ObjectField
	open := w.eachStructField(st, func(kebab string, fld *ast.Field, _ bool) {
		out = append(out, objectField(kebab, w.operationFieldType(kebab, fld)))
	})
	return typecheck.Type{Kind: typecheck.Object, Fields: out, Open: open}
}

// objectField builds one Object field from a struct field's kebab
// name and type. A *T Go field arrives as an Optional-kind type;
// nested object fields record optionality on the ObjectField.Optional
// flag with the inner type unwrapped, matching what FromLang produces
// for an optional() declaration. Without this the inferrer's
// missing-field check treats every pointer field as required.
func objectField(name string, t typecheck.Type) typecheck.ObjectField {
	if t.Kind == typecheck.Optional {
		return typecheck.ObjectField{Name: name, Type: t.Unwrap(), Optional: true}
	}
	return typecheck.ObjectField{Name: name, Type: t}
}

func findModuleFunc(files []*ast.File) *ast.FuncDecl {
	return findPackageFunc(files, "Library")
}

func findPackageFunc(files []*ast.File, name string) *ast.FuncDecl {
	for _, f := range files {
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			if fn.Recv != nil {
				continue
			}
			if fn.Name.Name == name {
				return fn
			}
		}
	}
	return nil
}

func extractRegistrations(fn *ast.FuncDecl) []registration {
	var out []registration
	if fn.Body == nil {
		return out
	}
	for _, stmt := range fn.Body.List {
		ret, ok := stmt.(*ast.ReturnStmt)
		if !ok || len(ret.Results) != 1 {
			continue
		}
		composite := unwrapModuleLiteral(ret.Results[0])
		if composite == nil {
			continue
		}
		for _, el := range composite.Elts {
			kv, ok := el.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			fieldName, ok := identName(kv.Key)
			if !ok {
				continue
			}
			if fieldName != "Resources" && fieldName != "DataSources" &&
				fieldName != "Actions" {
				continue
			}
			mapLit, ok := kv.Value.(*ast.CompositeLit)
			if !ok {
				continue
			}
			for _, entry := range mapLit.Elts {
				ekv, ok := entry.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				kebab, ok := stringLit(ekv.Key)
				if !ok {
					continue
				}
				inputRef, outputRef, ok := refsFromMakeCall(ekv.Value)
				if !ok {
					continue
				}
				out = append(out, registration{
					Field:     fieldName,
					Name:      kebab,
					InputRef:  inputRef,
					OutputRef: outputRef,
				})
			}
		}
	}
	return out
}

// extractConfigurationRef finds the Configuration entry of the
// Library() return literal and returns the type and initializer behind
// its New function. found reports whether the library declares a
// Configuration at all; ok reports whether the struct type could be
// read from source, which requires the direct form
// `New: func() any { return &T{} }` (a `&pkg.T{}` works too).
type importedPackageLoader func(
	from *indexedPackage, alias string, pos token.Pos,
) (*indexedPackage, bool)

func extractConfigurationRef(
	fn *ast.FuncDecl,
	pkg *indexedPackage,
	load importedPackageLoader,
) (ref typeRef, init *ast.CompositeLit, found, ok bool) {
	if fn.Body == nil {
		return typeRef{}, nil, false, false
	}
	for _, stmt := range fn.Body.List {
		ret, retOk := stmt.(*ast.ReturnStmt)
		if !retOk || len(ret.Results) != 1 {
			continue
		}
		composite := unwrapModuleLiteral(ret.Results[0])
		if composite == nil {
			continue
		}
		for _, el := range composite.Elts {
			kv, kvOk := el.(*ast.KeyValueExpr)
			if !kvOk {
				continue
			}
			if name, nameOk := identName(kv.Key); !nameOk || name != "Configuration" {
				continue
			}
			ctLit := unwrapModuleLiteral(kv.Value)
			if ctLit == nil {
				return configurationCallRef(kv.Value, pkg, load, map[*ast.FuncDecl]bool{})
			}
			return configurationTypeRef(ctLit)
		}
	}
	return typeRef{}, nil, false, false
}

func configurationCallRef(
	e ast.Expr,
	pkg *indexedPackage,
	load importedPackageLoader,
	visiting map[*ast.FuncDecl]bool,
) (ref typeRef, init *ast.CompositeLit, found, ok bool) {
	call, callOk := e.(*ast.CallExpr)
	if !callOk || len(call.Args) != 0 {
		return typeRef{}, nil, true, false
	}
	if name, nameOk := identName(call.Fun); nameOk {
		if name != "LibraryConfiguration" {
			return typeRef{}, nil, true, false
		}
		fn := findPackageFunc(pkg.files, "LibraryConfiguration")
		if fn == nil {
			return typeRef{}, nil, true, false
		}
		return extractLibraryConfigurationRefSeen(fn, pkg, load, visiting)
	}
	selector, selectorOk := call.Fun.(*ast.SelectorExpr)
	if !selectorOk || selector.Sel.Name != "LibraryConfiguration" {
		return typeRef{}, nil, true, false
	}
	alias, aliasOk := identName(selector.X)
	if !aliasOk || load == nil {
		return typeRef{}, nil, true, false
	}
	targetPkg, targetOk := load(pkg, alias, selector.Pos())
	if !targetOk {
		return typeRef{}, nil, true, false
	}
	fn := findPackageFunc(targetPkg.files, "LibraryConfiguration")
	if fn == nil {
		return typeRef{}, nil, true, false
	}
	ref, init, found, ok = extractLibraryConfigurationRefSeen(fn, targetPkg, load, visiting)
	return qualifyTypeRef(ref, targetPkg), init, found, ok
}

func extractLibraryConfigurationRef(
	fn *ast.FuncDecl,
	pkg *indexedPackage,
	load importedPackageLoader,
) (ref typeRef, init *ast.CompositeLit, found, ok bool) {
	return extractLibraryConfigurationRefSeen(fn, pkg, load, map[*ast.FuncDecl]bool{})
}

func extractLibraryConfigurationRefSeen(
	fn *ast.FuncDecl,
	pkg *indexedPackage,
	load importedPackageLoader,
	visiting map[*ast.FuncDecl]bool,
) (ref typeRef, init *ast.CompositeLit, found, ok bool) {
	if fn.Body == nil {
		return typeRef{}, nil, false, false
	}
	if visiting[fn] {
		return typeRef{}, nil, true, false
	}
	visiting[fn] = true
	defer delete(visiting, fn)
	for _, stmt := range fn.Body.List {
		ret, retOk := stmt.(*ast.ReturnStmt)
		if !retOk || len(ret.Results) != 1 {
			continue
		}
		ctLit := unwrapModuleLiteral(ret.Results[0])
		if ctLit == nil {
			return configurationCallRef(ret.Results[0], pkg, load, visiting)
		}
		ref, init, found, ok = configurationTypeRef(ctLit)
		return qualifyTypeRef(ref, pkg), init, found, ok
	}
	return typeRef{}, nil, true, false
}

func qualifyTypeRef(ref typeRef, pkg *indexedPackage) typeRef {
	if ref.TypeName == "" || ref.ImportPath != "" || pkg == nil {
		return ref
	}
	if ref.PkgAlias != "" {
		if importPath := pkg.importPathFor(ref.PkgAlias, ref.Pos); importPath != "" {
			ref.ImportPath = importPath
			ref.PkgAlias = ""
		}
		return ref
	}
	ref.ImportPath = pkg.importPath
	return ref
}

func configurationTypeRef(
	ctLit *ast.CompositeLit,
) (ref typeRef, init *ast.CompositeLit, found, ok bool) {
	for _, cel := range ctLit.Elts {
		ckv, ckvOk := cel.(*ast.KeyValueExpr)
		if !ckvOk {
			continue
		}
		if name, nameOk := identName(ckv.Key); !nameOk || name != "New" {
			continue
		}
		return configurationNewRef(ckv.Value)
	}
	return typeRef{}, nil, true, false
}

// configurationNewRef reads the struct type behind a ConfigurationType
// New field. Only a function literal whose single return is an
// address-of composite literal names the type in source.
func configurationNewRef(e ast.Expr) (ref typeRef, init *ast.CompositeLit, found, ok bool) {
	lit, litOk := e.(*ast.FuncLit)
	if !litOk || lit.Body == nil {
		return typeRef{}, nil, true, false
	}
	for _, stmt := range lit.Body.List {
		ret, retOk := stmt.(*ast.ReturnStmt)
		if !retOk || len(ret.Results) != 1 {
			continue
		}
		cl := unwrapModuleLiteral(ret.Results[0])
		if cl == nil {
			return typeRef{}, nil, true, false
		}
		r, refOk := outputTypeRef(cl.Type)
		return r, cl, true, refOk
	}
	return typeRef{}, nil, true, false
}

// extractFunctions returns each function in the Functions map of the
// Library() return literal keyed to its declared arity. The FunctionType
// values hold a Go func the dev CLI cannot run, but the name and the
// ArgCount/Variadic fields let the reference checker reject a call to an
// unknown function or one given the wrong number of arguments.
func extractFunctions(
	fn *ast.FuncDecl, files []*ast.File, errs *[]error,
) map[string]typecheck.FuncSig {
	out := map[string]typecheck.FuncSig{}
	if fn.Body == nil {
		return out
	}
	for _, stmt := range fn.Body.List {
		ret, ok := stmt.(*ast.ReturnStmt)
		if !ok || len(ret.Results) != 1 {
			continue
		}
		composite := unwrapModuleLiteral(ret.Results[0])
		if composite == nil {
			continue
		}
		for _, el := range composite.Elts {
			kv, ok := el.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			fieldName, ok := identName(kv.Key)
			if !ok || fieldName != "Functions" {
				continue
			}
			mapLit, ok := kv.Value.(*ast.CompositeLit)
			if !ok {
				continue
			}
			for _, entry := range mapLit.Elts {
				ekv, ok := entry.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				if name, ok := stringLit(ekv.Key); ok {
					out[name] = functionSig(name, ekv.Value, files, errs)
				}
			}
		}
	}
	return out
}

// functionSig reads a function registration's signature. A MakeFunc
// call takes parameter and result types from the registered function's
// declaration; that is the only registration form, since anything else
// gives the checker a function it cannot type.
func functionSig(
	name string, e ast.Expr, files []*ast.File, errs *[]error,
) typecheck.FuncSig {
	if call, ok := e.(*ast.CallExpr); ok {
		return makeFuncSig(name, call, files, errs)
	}
	msg := fmt.Errorf("function %q: register with runtime.MakeFunc", name)
	if _, ok := e.(*ast.CompositeLit); ok {
		msg = fmt.Errorf(
			"function %q: register with runtime.MakeFunc; "+
				"a FunctionType literal declares no types", name)
	}
	if errs != nil {
		*errs = append(*errs, msg)
	}
	return typecheck.FuncSig{Result: typecheck.TUnknown()}
}

// makeFuncSig resolves a runtime.MakeFunc registration to its full
// signature by reading the registered function's declaration: the fn
// argument must name a function in the package or be a function
// literal. A registration outside that form, an unresolvable name,
// results other than (value, error), or an unsupported parameter type
// records an error, so a malformed registration fails the compile.
func makeFuncSig(
	name string, call *ast.CallExpr, files []*ast.File, errs *[]error,
) typecheck.FuncSig {
	addErr := func(format string, args ...any) {
		if errs != nil {
			*errs = append(*errs, fmt.Errorf(format, args...))
		}
	}
	if calleeName(call.Fun) != "MakeFunc" {
		addErr("function %q: register with runtime.MakeFunc", name)
		return typecheck.FuncSig{Result: typecheck.TUnknown()}
	}
	if len(call.Args) != 3 {
		addErr("function %q: MakeFunc takes a name, a description, and a function", name)
		return typecheck.FuncSig{Result: typecheck.TUnknown()}
	}
	var ft *ast.FuncType
	switch f := call.Args[2].(type) {
	case *ast.Ident:
		decl := findFuncDecl(files, f.Name)
		if decl == nil {
			addErr("function %q: MakeFunc references %s, which is not a function in the package",
				name, f.Name)
			return typecheck.FuncSig{Result: typecheck.TUnknown()}
		}
		ft = decl.Type
	case *ast.FuncLit:
		ft = f.Type
	default:
		addErr("function %q: the MakeFunc function must be a package function name"+
			" or a function literal", name)
		return typecheck.FuncSig{Result: typecheck.TUnknown()}
	}
	validateFuncDecl(name, ft, addErr)
	return funcTypeSig(ft)
}

// calleeName returns the bare name a call invokes, the selector's last
// segment for a qualified call.
func calleeName(fun ast.Expr) string {
	switch f := fun.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		return f.Sel.Name
	}
	return ""
}

// findFuncDecl returns the package-level function with the given name,
// or nil. Methods do not match.
func findFuncDecl(files []*ast.File, name string) *ast.FuncDecl {
	for _, f := range files {
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if ok && fn.Recv == nil && fn.Name.Name == name {
				return fn
			}
		}
	}
	return nil
}

// validateFuncDecl records an error unless the declared signature
// returns (value, error) and every parameter is a type the evaluator's
// values convert to, mirroring what MakeFunc enforces at registration
// so the mistake fails the compile first.
func validateFuncDecl(name string, ft *ast.FuncType, addErr func(string, ...any)) {
	results := 0
	if ft.Results != nil {
		for _, f := range ft.Results.List {
			results += max(len(f.Names), 1)
		}
	}
	if results != 2 {
		word := "results"
		if results == 1 {
			word = "result"
		}
		addErr("function %q must return (value, error), got %d %s", name, results, word)
	} else {
		last := ft.Results.List[len(ft.Results.List)-1]
		if id, ok := last.Type.(*ast.Ident); !ok || id.Name != "error" {
			addErr("function %q must return (value, error)", name)
		}
		if !supportedFunctionValueType(ft.Results.List[0].Type) {
			addErr("function %q result has an unsupported type", name)
		}
	}
	if ft.Params == nil {
		return
	}
	pos := 0
	for _, fld := range ft.Params.List {
		typ := fld.Type
		if ell, ok := typ.(*ast.Ellipsis); ok {
			typ = ell.Elt
		}
		for range max(len(fld.Names), 1) {
			pos++
			if !supportedParamType(typ) {
				addErr("function %q parameter %d has an unsupported type", name, pos)
			}
		}
	}
}

// supportedParamType mirrors MakeFunc's parameter rule over the AST:
// bool, int64, float64, string, any, or a slice or string-keyed map of
// those.
func supportedParamType(e ast.Expr) bool {
	if isByteSlice(e) {
		return true
	}
	return supportedFunctionValueType(e)
}

func supportedFunctionValueType(e ast.Expr) bool {
	switch t := e.(type) {
	case *ast.Ident:
		switch t.Name {
		case "bool", "int64", "float64", "string", "any":
			return true
		}
		return false
	case *ast.InterfaceType:
		return t.Methods == nil || len(t.Methods.List) == 0
	case *ast.ArrayType:
		return t.Len == nil && supportedFunctionValueType(t.Elt)
	case *ast.MapType:
		key, ok := t.Key.(*ast.Ident)
		return ok && key.Name == "string" && supportedFunctionValueType(t.Value)
	}
	return false
}

func isByteSlice(e ast.Expr) bool {
	slice, ok := e.(*ast.ArrayType)
	if !ok || slice.Len != nil {
		return false
	}
	elem, ok := slice.Elt.(*ast.Ident)
	return ok && elem.Name == "byte"
}

// funcTypeSig maps a declared signature onto the inferrer's view of
// it: one parameter type per declared name (a shared type spec counts
// each), the element type of a final ellipsis as the variadic tail,
// and the first result as the result type.
func funcTypeSig(ft *ast.FuncType) typecheck.FuncSig {
	var sig typecheck.FuncSig
	sig.Result = typecheck.TUnknown()
	if ft.Results != nil && len(ft.Results.List) > 0 {
		sig.Result = astValueType(ft.Results.List[0].Type)
	}
	if ft.Params == nil {
		return sig
	}
	for _, fld := range ft.Params.List {
		if ell, ok := fld.Type.(*ast.Ellipsis); ok {
			elem := astParamType(ell.Elt)
			sig.Variadic = &elem
			continue
		}
		t := astParamType(fld.Type)
		for range max(len(fld.Names), 1) {
			sig.Params = append(sig.Params, t)
		}
	}
	return sig
}

func astParamType(e ast.Expr) typecheck.Type {
	if isByteSlice(e) {
		return typecheck.TBytes()
	}
	return astValueType(e)
}

// astValueType maps a declared parameter or result type onto the
// language type it converts to and from. A spelling outside the
// supported set reads as Unknown, which checks nothing.
func astValueType(e ast.Expr) typecheck.Type {
	switch t := e.(type) {
	case *ast.Ident:
		switch t.Name {
		case "bool":
			return typecheck.TBoolean()
		case "int64":
			return typecheck.TInteger()
		case "float64":
			return typecheck.TNumber()
		case "string":
			return typecheck.TString()
		case "any":
			return typecheck.TOpaque()
		}
	case *ast.InterfaceType:
		if t.Methods == nil || len(t.Methods.List) == 0 {
			return typecheck.TOpaque()
		}
	case *ast.ArrayType:
		if t.Len == nil {
			return typecheck.TList(astValueType(t.Elt))
		}
	case *ast.MapType:
		if key, ok := t.Key.(*ast.Ident); ok && key.Name == "string" {
			return typecheck.TMap(astValueType(t.Value))
		}
	}
	return typecheck.TUnknown()
}

// refsFromMakeCall extracts the input and output type references
// from a `runtime.MakeResource[T, Out, any](definition)` call. It accepts the
// `With` variants too. The first type argument is the input
// (receiver) type; the second is the output type. Any leading `*`
// is stripped from either so the caller looks up the struct itself.
func refsFromMakeCall(e ast.Expr) (input, output typeRef, ok bool) {
	call, callOk := e.(*ast.CallExpr)
	if !callOk {
		return typeRef{}, typeRef{}, false
	}
	indices := indexedTypeArgs(call.Fun)
	if len(indices) < 2 {
		return typeRef{}, typeRef{}, false
	}
	input, inOk := outputTypeRef(indices[0])
	output, outOk := outputTypeRef(indices[1])
	if !outOk {
		return typeRef{}, typeRef{}, false
	}
	if !inOk {
		input = typeRef{}
	}
	return input, output, true
}

// indexedTypeArgs returns the type-argument expressions on a generic
// call's function part, in source order. The call
// `MakeResource[T, Out, any](definition)`
// has fn = IndexListExpr{ X: MakeResource, Indices: [T, Out] }.
// For a single type argument, it returns the single index.
func indexedTypeArgs(fn ast.Expr) []ast.Expr {
	switch v := fn.(type) {
	case *ast.IndexListExpr:
		return v.Indices
	case *ast.IndexExpr:
		return []ast.Expr{v.Index}
	}
	return nil
}

// outputTypeRef converts a type-argument expression like `*VpcOutput`
// or `*resources.VpcOutput` into a typeRef. A leading `*` is
// stripped.
func outputTypeRef(e ast.Expr) (typeRef, bool) {
	if star, ok := e.(*ast.StarExpr); ok {
		e = star.X
	}
	switch v := e.(type) {
	case *ast.Ident:
		return typeRef{TypeName: v.Name, Pos: v.Pos()}, true
	case *ast.SelectorExpr:
		pkg, ok := identName(v.X)
		if !ok {
			return typeRef{}, false
		}
		return typeRef{PkgAlias: pkg, TypeName: v.Sel.Name, Pos: v.Pos()}, true
	}
	return typeRef{}, false
}

// unwrapModuleLiteral takes the expression in `return &runtime.Library{...}`
// and returns the composite literal. Accepts `&Library{...}` or
// `&pkg.Library{...}` (with or without the address-of); returns nil when
// the shape doesn't match.
func unwrapModuleLiteral(e ast.Expr) *ast.CompositeLit {
	if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
		e = u.X
	}
	cl, ok := e.(*ast.CompositeLit)
	if !ok {
		return nil
	}
	return cl
}

func findTypeSpec(files []*ast.File, name string) *ast.TypeSpec {
	for _, f := range files {
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, spec := range gd.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok {
					continue
				}
				if ts.Name.Name == name {
					return ts
				}
			}
		}
	}
	return nil
}

// parseUBFieldTag reads a field's `ub` struct tag from its source
// form, through the same parser the codec uses at run time. name is
// empty when the field falls back to its kebab-cased Go name. unknown
// options are returned for warning, so a typo like "sensitiv" cannot
// quietly leave a secret unmasked.
func parseUBFieldTag(tag *ast.BasicLit) (name string, skip, sensitive bool, unknown []string) {
	t := fieldUBTag(tag)
	return t.Name, t.Skip || t.Remain, t.Sensitive, t.Unknown
}

// fieldLabel names a struct field for an error message, using the
// first declared name or "embedded" for an embedded field.
func fieldLabel(fld *ast.Field) string {
	if len(fld.Names) > 0 {
		return fld.Names[0].Name
	}
	return "embedded"
}

func identName(e ast.Expr) (string, bool) {
	id, ok := e.(*ast.Ident)
	if !ok {
		return "", false
	}
	return id.Name, true
}

func stringLit(e ast.Expr) (string, bool) {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	s, err := unquoteString(lit.Value)
	if err != nil {
		return "", false
	}
	return s, true
}

// boolLit reads a true or false literal.
func boolLit(e ast.Expr) (bool, bool) {
	id, ok := e.(*ast.Ident)
	if !ok {
		return false, false
	}
	switch id.Name {
	case "true":
		return true, true
	case "false":
		return false, true
	}
	return false, false
}

func unquoteString(s string) (string, error) {
	return strconv.Unquote(s)
}

func packageModuleRoot(dir string) (ModuleRoot, string) {
	moduleDir, modulePath, ok := findGoModule(dir)
	if !ok {
		return ModuleRoot{Dir: dir}, ""
	}
	importPath := modulePath
	if rel, err := filepath.Rel(moduleDir, dir); err == nil && rel != "." {
		importPath = pathpkg.Join(modulePath, filepath.ToSlash(rel))
	}
	return ModuleRoot{Path: modulePath, Dir: moduleDir}, importPath
}

func findGoModule(dir string) (moduleDir, modulePath string, ok bool) {
	for cur := filepath.Clean(dir); ; cur = filepath.Dir(cur) {
		modulePath := readGoModPath(cur)
		if modulePath != "" {
			return cur, modulePath, true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", "", false
		}
	}
}

// readGoModPath reads the `module <path>` declaration from a go.mod
// at dir. Returns "" when the file is missing or malformed; callers
// fall back to treating subpackage references as unresolvable.
func readGoModPath(dir string) string {
	data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		return ""
	}
	return modfile.ModulePath(data)
}

func fieldUBTag(tag *ast.BasicLit) ub.Tag {
	if tag == nil {
		return ub.Tag{}
	}
	raw, err := strconv.Unquote(tag.Value)
	if err != nil {
		return ub.Tag{}
	}
	return ub.ParseTag(reflect.StructTag(raw).Get("ub"))
}

func (w *walker) collectionElementType(expression ast.Expr) typecheck.Type {
	copy := *w
	copy.permissionPath = append(append([]string{}, w.permissionPath...), "*")
	return copy.typeFromAST(expression)
}

func (w *walker) operationFieldType(name string, field *ast.Field) typecheck.Type {
	previous := w.permissionPath
	w.permissionPath = append(append([]string{}, previous...), name)
	defer func() { w.permissionPath = previous }()
	if w.nonpersistentPaths != nil && fieldUBTag(field.Tag).AllowNonpersistent {
		*w.nonpersistentPaths = append(*w.nonpersistentPaths, strings.Join(w.permissionPath, "."))
	}
	return w.typeFromAST(field.Type)
}

func requiredConfigurationAPI(function *ast.FuncDecl) string {
	if function == nil || function.Body == nil {
		return ""
	}
	for _, stmt := range function.Body.List {
		ret, ok := stmt.(*ast.ReturnStmt)
		if !ok || len(ret.Results) != 1 {
			continue
		}
		composite := unwrapModuleLiteral(ret.Results[0])
		if composite == nil {
			continue
		}
		for _, el := range composite.Elts {
			kv, ok := el.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			key, ok := kv.Key.(*ast.Ident)
			if !ok || key.Name != "Compatibility" {
				continue
			}
			literal, ok := kv.Value.(*ast.CompositeLit)
			if !ok {
				return ""
			}
			for _, element := range literal.Elts {
				entry, ok := element.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				name, ok := entry.Key.(*ast.Ident)
				if !ok || name.Name != "RequiredAPI" {
					continue
				}
				if value, ok := entry.Value.(*ast.BasicLit); ok {
					required, _ := strconv.Unquote(value.Value)
					return required
				}
			}
			return ""
		}
	}
	return ""
}

func (w *walker) referenceOpen(ref typeRef) bool {
	cw := w.walkerForRef(ref)
	if cw == nil {
		return false
	}
	return cw.namedTypeFromIdent(ref.TypeName).Open
}

func (w *walker) resolveUnderlying(e ast.Expr, seen map[string]bool) (*walker, ast.Expr) {
	switch t := e.(type) {
	case *ast.ParenExpr:
		return w.resolveUnderlying(t.X, seen)
	case *ast.Ident:
		key := w.importPath + "." + t.Name
		if seen[key] {
			return w, e
		}
		seen[key] = true
		if spec := findTypeSpec(w.files, t.Name); spec != nil {
			return w.resolveUnderlying(spec.Type, seen)
		}
	case *ast.SelectorExpr:
		if pkg, ok := identName(t.X); ok {
			if sub := w.sub(w.importPathFor(pkg, t.Pos())); sub != nil {
				return sub.resolveUnderlying(t.Sel, seen)
			}
		}
	}
	return w, e
}

func (w *walker) structOpen(st *ast.StructType) bool {
	open := false
	if st == nil || st.Fields == nil {
		return false
	}
	alreadyValidated := w.validatedStructs != nil && w.validatedStructs[st]
	if w.validatedStructs != nil {
		w.validatedStructs[st] = true
	}
	names := map[string]bool{}
	for _, f := range st.Fields.List {
		if fieldUBTag(f.Tag).Remain {
			open = true
			break
		}
	}
	if alreadyValidated {
		return open
	}
	isOpen := open
	open = false
	for _, f := range st.Fields.List {
		tag := fieldUBTag(f.Tag)
		if !tag.Remain {
			if !tag.Skip {
				for _, fieldName := range exportedFieldNames(f) {
					name := tag.FieldName(fieldName)
					if isOpen && names[name] && w.errs != nil {
						*w.errs = append(*w.errs, fmt.Errorf("ambiguous declared name %q", name))
					}
					names[name] = true
				}
			}
			continue
		}
		var err error
		if open {
			err = fmt.Errorf("multiple remainder fields")
		}
		open = true
		if e := tag.ValidateRemain(); e != nil {
			err = e
		}
		if len(f.Names) != 1 || !f.Names[0].IsExported() {
			err = fmt.Errorf("remainder field must be exported and non-anonymous")
		}
		mw, underlying := w.resolveUnderlying(f.Type, map[string]bool{})
		mt, ok := underlying.(*ast.MapType)
		valid := false
		if ok {
			kw, key := mw.resolveUnderlying(mt.Key, map[string]bool{})
			k, stringKey := key.(*ast.Ident)
			valid = stringKey && k.Name == "string" && findTypeSpec(kw.files, "string") == nil &&
				mw.emptyInterface(mt.Value, map[string]bool{})
		}
		if !valid {
			err = fmt.Errorf("remainder field must be a string-keyed map of opaque values")
		}
		if err != nil && w.errs != nil {
			*w.errs = append(*w.errs, fmt.Errorf("%s: %w", fieldLabel(f), err))
		}
	}
	return open
}

func containsOpen(fields map[string]typecheck.Type) bool {
	var visit func(typecheck.Type) bool
	visit = func(t typecheck.Type) bool {
		if t.Open {
			return true
		}
		if t.Elem != nil && visit(*t.Elem) {
			return true
		}
		for _, f := range t.Fields {
			if visit(f.Type) {
				return true
			}
		}
		return false
	}
	for _, t := range fields {
		if visit(t) {
			return true
		}
	}
	return false
}

func (c *analysisContext) requireOpenAPI() {
	required := requiredConfigurationAPI(findPackageFunc(c.root.files, "Library"))
	if err := libraryapi.RequireCapability(required, "1.2", "open Go objects"); err != nil {
		c.errs = append(c.errs, err)
	}
}

func (w *walker) emptyInterface(expression ast.Expr, seen map[string]bool) bool {
	cw, underlying := w.resolveUnderlying(expression, seen)
	switch t := underlying.(type) {
	case *ast.Ident:
		return t.Name == "any" && findTypeSpec(cw.files, "any") == nil
	case *ast.InterfaceType:
		if t.Methods == nil {
			return true
		}
		for _, field := range t.Methods.List {
			if len(field.Names) > 0 || !cw.emptyInterface(field.Type, maps.Clone(seen)) {
				return false
			}
		}
		return true
	}
	return false
}
