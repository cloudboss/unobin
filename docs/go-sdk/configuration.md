# Configuration

A Go library can declare configuration that applies to every node under an import alias.

The runtime decodes a configuration object for each import alias in a factory or composite invocation. Resources, data sources, and actions under that alias share the object. Separate aliases and composite invocations have independent bindings. The configuration's `New` function must return a fresh instance on every call.

Treat configuration passed to library callbacks as read-only, including nested maps, slices, and pointers. Callbacks can run concurrently. Keep mutable operation data in local variables or on the node's receiver. Create a private copy before changing configuration values.

```go
type Configuration struct {
    Region      string
    Profile     *string
    Tags        map[string]string
    MaybeTags   *map[string]string `ub:"maybe-tags"`
    DefaultTags map[string]string  `ub:"default-tags"`
    MaxAttempts int64              `ub:"max-attempts"`
}

func (c Configuration) Defaults() []defaults.Default {
    return []defaults.Default{
        defaults.Value(c.DefaultTags, map[string]string{"managed-by": "unobin"}),
        defaults.Value(c.MaxAttempts, int64(3)),
        defaults.NullableValue(c.Profile, "default"),
    }
}

func (c Configuration) Constraints() []constraint.Constraint {
    return []constraint.Constraint{
        constraint.Must(constraint.NotEmpty(c.Region)).Message("region is required"),
        constraint.Must(constraint.AtLeast(c.MaxAttempts, 1)).
            Message("max-attempts must be positive"),
    }
}

func Library() *runtime.Library {
    return &runtime.Library{
        Name: "cloud",
        Compatibility: runtime.LibraryCompatibility{RequiredAPI: "1.0"},
        Configuration: &cfg.ConfigurationType[*Configuration]{
            Description: "Cloud connection settings.",
            New:         func() *Configuration { return &Configuration{} },
        },
    }
}
```

Use `runtime.NoConfig` as the config type parameter when a library has no configuration.

## Field model

Configuration structs use the same ordinary Go field model as resource, data source,
and action input structs:

- `string`, `bool`, `int64`, `float64`, and `any` map to UB scalar types.
- `[]T` maps to `list(T)`.
- `map[string]T` maps to `map(T)`.
- Nested structs map to UB objects.
- `*T` makes a field optional.
- `ub:"name"` changes the UB field name.
- `ub:"-"` omits a Go field from the UB schema.

Plain map and slice fields are required like other non-pointer fields. Pointer fields such as `*map[string]string` are nullable and may be omitted. Use `Defaults()` with `defaults.Value` when a non-pointer field may be omitted because the compiler should insert a real value. Use `defaults.NullableValue` when a pointer field should default on omission while explicit `null` remains null. Use `Constraints()` for config validation. Defaults are applied before constraints and before the decoded config reaches resources, data sources, or actions.

A default on a nested field applies only when its parent object exists. For example, if `identity.profile` defaults to `"dev"`, then `identity: {}` gives the library that profile. Omitting an optional `identity` leaves its Go pointer nil.

## Source use

A factory input can use the configuration schema:

```ub
inputs: {
  cloud: {
    type: library-config('github.com/example/cloud')
    default: {
      region: 'us-west-2'
      tags: { owner: 'platform' }
    }
  }
}

imports: { cloud: 'github.com/example/cloud' }

library-configs: {
  cloud: input.cloud
}
```

Every resource, data source, and action under the `cloud` alias receives that config type at runtime. Functions receive only their explicit arguments.

## Separate configuration packages

A repository can keep its configuration entry point in a separate Go package.
That package defines both `Library()` and `LibraryConfiguration()`:

```go
package config

import (
    "example.com/aws/awscfg"
    "github.com/cloudboss/unobin/pkg/runtime"
    "github.com/cloudboss/unobin/pkg/sdk/cfg"
)

func LibraryConfiguration() *cfg.ConfigurationType[*awscfg.Configuration] {
    return &cfg.ConfigurationType[*awscfg.Configuration]{
        Description: "AWS settings.",
        New: func() *awscfg.Configuration {
            return &awscfg.Configuration{}
        },
    }
}

func Library() *runtime.Library {
    return &runtime.Library{
        Name:          "aws.config",
        Compatibility: runtime.LibraryCompatibility{RequiredAPI: "1.0"},
        Configuration: LibraryConfiguration(),
    }
}
```

A service package can use that entry point from `Library().Configuration`:

```go
package service

import (
    "example.com/aws/config"
    "github.com/cloudboss/unobin/pkg/runtime"
)

func Library() *runtime.Library {
    return &runtime.Library{
        Name:          "aws-service",
        Compatibility: runtime.LibraryCompatibility{RequiredAPI: "1.0"},
        Configuration: config.LibraryConfiguration(),
    }
}
```

`LibraryConfiguration()` may return a configuration type from the same package
or from another package in the same module. The schema identity is the resolved
Go type, such as `example.com/aws/awscfg.Configuration`.

Both entry points must return readable configuration registrations with the same
Go type identity and schema digest. This check applies when reading the package
as a library and when reading only its configuration schema.

Factory source names the configuration package in `library-config(...)` and
binds the resulting value to the service alias:

```ub
inputs: {
  aws: { type: library-config('example.com/aws//config') }
}

imports: {
  service: 'example.com/aws//service'
}

library-configs: {
  service: input.aws
}
```

For remote dependencies, the `library-config(...)` path must resolve to a Go
package with both entry points. `unobin deps sync` includes that package path
when it builds `project-lock.ub`.

## Nonpersistent fields

Libraries targeting implementation API `1.2` or later can mark configuration fields with `allow-nonpersistent` in the `ub` struct tag:

```go
type Configuration struct {
    Region string `ub:"region"`
    Token  string `ub:"token,allow-nonpersistent"`
}
```

Marked fields (and descendants of marked struct, slice, or map containers) accept values derived from `@persist: false` data sources. Live callbacks receive the decoded temporary value during the current operation, while saved plans and snapshots write a `temporary` marker without the value's bytes. Sibling public fields are still saved and checked for drift when applying a saved plan.

Rules for `allow-nonpersistent`:

- A library using `allow-nonpersistent` must declare `Compatibility: runtime.LibraryCompatibility{RequiredAPI: "1.2"}` or higher.
- `allow-nonpersistent` is valid only on library configuration types, never on resource, action, or data-source inputs or outputs.
- `allow-nonpersistent` fields cannot overlap with resource replacement configuration selectors in either ancestor or descendant direction.
- `Prior.Configuration` decodes saved historical public configuration into a zero value without invoking live configuration constructors, defaults, or validators, so omitted temporary fields decode as their Go zero value.
