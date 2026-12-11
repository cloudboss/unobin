package sourcecheck

import (
	"fmt"
	"path/filepath"
	"sync"

	"github.com/cloudboss/unobin/pkg/golibrary"
	"github.com/cloudboss/unobin/pkg/goschema"
	"github.com/cloudboss/unobin/pkg/runtime"
)

// SchemaCache memoizes Go library schema reads by source path.
type SchemaCache struct {
	mu                sync.Mutex
	compatibility     *golibrary.CompatibilityContext
	compatibilityErr  error
	baseCompatibility *golibrary.CompatibilityContext
	baseError         error
	read              func(sourcePath string) (*runtime.LibrarySchema, []string, error)
	readConfiguration func(sourcePath string) (*runtime.LibrarySchema, []string, error)
	entries           map[string]schemaCacheEntry
}

type schemaCacheEntry struct {
	snapshot              [32]byte
	schema                *runtime.LibrarySchema
	warnings              []string
	configurationSchema   *runtime.LibrarySchema
	configurationWarnings []string
}

func (c *SchemaCache) moduleRoots() []goschema.ModuleRoot {
	modules := c.compatibility.ModuleSources()
	roots := make([]goschema.ModuleRoot, 0, len(modules))
	for _, module := range modules {
		roots = append(roots, goschema.ModuleRoot{Path: module.Path, Dir: module.Dir})
	}
	return roots
}

func NewSchemaCacheWithCompatibility(
	compatibility *golibrary.CompatibilityContext, extra ...goschema.ModuleRoot,
) *SchemaCache {
	return NewSchemaCacheWithReadersAndCompatibility(
		compatibility, nil, nil, extra...,
	)
}

func NewSchemaCacheWithReadersAndCompatibility(
	compatibility *golibrary.CompatibilityContext,
	read func(string) (*runtime.LibrarySchema, []string, error),
	readConfiguration func(string) (*runtime.LibrarySchema, []string, error),
	extra ...goschema.ModuleRoot,
) *SchemaCache {
	var err error
	modules := make([]golibrary.ModuleSource, 0, len(extra))
	for _, root := range extra {
		modules = append(modules, golibrary.ModuleSource{Path: root.Path, Dir: root.Dir})
	}
	if compatibility == nil {
		compatibility, err = golibrary.NewCompatibilityContext(golibrary.CompatibilityOptions{
			Modules: modules,
		})
	} else if len(modules) > 0 {
		compatibility, err = compatibility.WithModules(modules)
	}
	return &SchemaCache{
		compatibility: compatibility, compatibilityErr: err,
		baseCompatibility: compatibility, baseError: err,
		read: read, readConfiguration: readConfiguration,
		entries: map[string]schemaCacheEntry{},
	}
}

func (c *SchemaCache) CompatibilityContext() *golibrary.CompatibilityContext {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.compatibility
}

func (c *SchemaCache) setCompatibility(
	compatibility *golibrary.CompatibilityContext,
) func() {
	c.mu.Lock()
	defer c.mu.Unlock()
	prev, prevErr := c.compatibility, c.compatibilityErr
	c.compatibility, c.compatibilityErr = compatibility, nil
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.compatibility, c.compatibilityErr = prev, prevErr
	}
}

func (c *SchemaCache) clearEntries() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.entries)
}

func (c *SchemaCache) prepareSourceLocked(sourcePath string, linked bool) (string, error) {
	if c.compatibilityErr != nil {
		return "", c.compatibilityErr
	}
	abs, err := filepath.Abs(sourcePath)
	if err != nil {
		return "", err
	}
	if err := c.compatibility.CheckDirectory(abs, linked); err != nil {
		delete(c.entries, abs)
		return "", err
	}
	snapshot, err := c.compatibility.SourceSnapshot(abs)
	if err != nil {
		delete(c.entries, abs)
		return "", err
	}
	if entry := c.entries[abs]; entry.snapshot != snapshot {
		c.entries[abs] = schemaCacheEntry{snapshot: snapshot}
	}
	return abs, nil
}

// NewSchemaCache returns a cache that reads Go source with extra module roots.
func NewSchemaCache(extra ...goschema.ModuleRoot) *SchemaCache {
	return NewSchemaCacheWithCompatibility(nil, extra...)
}

// NewSchemaCacheWithReader returns a cache that reads Go schemas through read.
func NewSchemaCacheWithReader(
	read func(sourcePath string) (*runtime.LibrarySchema, []string, error),
) *SchemaCache {
	return NewSchemaCacheWithReaders(read, read)
}

// NewSchemaCacheWithReaders returns a cache with separate readers for full
// libraries and config-schema packages.
func NewSchemaCacheWithReaders(
	read func(sourcePath string) (*runtime.LibrarySchema, []string, error),
	readConfiguration func(sourcePath string) (*runtime.LibrarySchema, []string, error),
	extra ...goschema.ModuleRoot,
) *SchemaCache {
	return NewSchemaCacheWithReadersAndCompatibility(nil, read, readConfiguration, extra...)
}

// Read returns the schema and warnings for the current source contents.
func (c *SchemaCache) Read(sourcePath string) (*runtime.LibrarySchema, []string, error) {
	if sourcePath == "" {
		return nil, nil, nil
	}
	c.mu.Lock()
	key, err := c.prepareSourceLocked(sourcePath, true)
	if err != nil {
		c.mu.Unlock()
		return nil, nil, err
	}
	if e, ok := c.entries[key]; ok && e.schema != nil {
		c.mu.Unlock()
		return e.schema, e.warnings, nil
	}
	snapshot := c.entries[key].snapshot
	readFn := c.read
	var roots []goschema.ModuleRoot
	if readFn == nil {
		roots = c.moduleRoots()
	}
	c.mu.Unlock()

	var schema *runtime.LibrarySchema
	var warnings []string
	if readFn != nil {
		schema, warnings, err = readFn(sourcePath)
	} else {
		schema, warnings, err = readGoSchema(sourcePath, roots...)
	}
	if err != nil {
		return nil, nil, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if _, err := c.prepareSourceLocked(sourcePath, true); err != nil {
		return nil, nil, err
	}
	if c.entries[key].snapshot != snapshot {
		delete(c.entries, key)
		return nil, nil, fmt.Errorf("library source changed while reading schema: %s", sourcePath)
	}
	e := c.entries[key]
	e.schema = schema
	e.warnings = warnings
	c.entries[key] = e
	return schema, warnings, nil
}

// ReadLibraryConfiguration returns the config schema for sourcePath.
func (c *SchemaCache) ReadLibraryConfiguration(
	sourcePath string,
) (*runtime.LibrarySchema, []string, error) {
	if sourcePath == "" {
		return nil, nil, nil
	}
	c.mu.Lock()
	key, err := c.prepareSourceLocked(sourcePath, false)
	if err != nil {
		c.mu.Unlock()
		return nil, nil, err
	}
	if e, ok := c.entries[key]; ok {
		if readableLibraryConfigSchema(e.schema) {
			c.mu.Unlock()
			return e.schema, e.warnings, nil
		}
		if e.configurationSchema != nil {
			c.mu.Unlock()
			return e.configurationSchema, e.configurationWarnings, nil
		}
	}
	snapshot := c.entries[key].snapshot
	readFn := c.readConfiguration
	var roots []goschema.ModuleRoot
	if readFn == nil {
		roots = c.moduleRoots()
	}
	c.mu.Unlock()

	var schema *runtime.LibrarySchema
	var warnings []string
	if readFn != nil {
		schema, warnings, err = readFn(sourcePath)
	} else {
		schema, warnings, err = readGoConfigurationSchema(sourcePath, roots...)
	}
	if err != nil {
		return nil, nil, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if _, err := c.prepareSourceLocked(sourcePath, false); err != nil {
		return nil, nil, err
	}
	if c.entries[key].snapshot != snapshot {
		delete(c.entries, key)
		return nil, nil, fmt.Errorf("library source changed while reading schema: %s", sourcePath)
	}
	e := c.entries[key]
	e.configurationSchema = schema
	e.configurationWarnings = warnings
	c.entries[key] = e
	return schema, warnings, nil
}

func readableLibraryConfigSchema(schema *runtime.LibrarySchema) bool {
	_, ok := runtime.LibraryConfigSchemaFromLibrarySchema("", schema)
	return ok
}

func readGoSchema(
	sourcePath string,
	extra ...goschema.ModuleRoot,
) (*runtime.LibrarySchema, []string, error) {
	if sourcePath == "" {
		return nil, nil, nil
	}
	moduleRoot, err := golibrary.FindModuleRoot(sourcePath)
	if err != nil {
		return nil, nil, err
	}
	if _, err := golibrary.ValidatePackage(moduleRoot, sourcePath); err != nil {
		return nil, nil, err
	}
	return goschema.Read(sourcePath, extra...)
}

func readGoConfigurationSchema(
	sourcePath string,
	extra ...goschema.ModuleRoot,
) (*runtime.LibrarySchema, []string, error) {
	if sourcePath == "" {
		return nil, nil, nil
	}
	return goschema.ReadLibraryConfiguration(sourcePath, extra...)
}
