# Schemas, constraints, defaults

The compiler reads Go library source to derive input schemas, configuration schemas,
output fields, constraints, and defaults.

## Struct fields

Input and configuration structs become Unobin object fields. Field names use kebab
case by default, and `ub` tags can set the Unobin name:

```go
type File struct {
    Path          string
    Mode          int
    CreateParents bool `ub:"create-parents"`
    Tags          map[string]string
    MaybeTags     *map[string]string `ub:"maybe-tags"`
    Profile       *string
    Labels        *[]string
}
```

Pointer fields are optional and accept explicit `null`. Non-pointer fields,
including maps and slices, are required unless `Defaults()` declares a real value
with `defaults.Value`. Output structs use the same field naming rules. An output
field can be marked sensitive:

```go
type SecretOutput struct {
    Label string
    Value string `ub:",sensitive"`
}
```

## Defaults

A type can declare defaults with a `Defaults` method:

```go
func (f File) Defaults() []defaults.Default {
    return []defaults.Default{
        defaults.Value(f.CreateParents, true),
        defaults.Value(f.Tags, map[string]string{}),
        defaults.NullableValue(f.Profile, "dev"),
    }
}
```

`defaults.Value` fills a non-pointer field when a body omits it. Use
`defaults.NullableValue` for a pointer field where omission should produce a
non-null default while explicit `null` remains null. Pointer fields with no default
express optional input without a default. For maps and slices, use composite
literals such as `map[string]string{}` or `[]string{"a", "b"}`. The same defaults
method model applies to library configuration structs.

## Constraints

A type can declare cross-field constraints:

```go
func (f File) Constraints() []constraint.Constraint {
    return []constraint.Constraint{
        constraint.Must(constraint.NotEmpty(f.Path)).Message("path is required"),
        constraint.Must(constraint.AtLeast(f.Mode, 0)).Message("mode must be non-negative"),
        constraint.ForEach(f.Labels, func(label string) []constraint.Constraint {
            return []constraint.Constraint{
                constraint.Must(constraint.NotEmpty(label)).
                    Message("labels must be non-empty"),
            }
        }),
    }
}
```

Set constraints include `ExactlyOneOf`, `AtLeastOneOf`, `AtMostOneOf`,
`RequiredTogether`, `RequiredWith`, and `ForbiddenWith`. Predicate constraints use
`Must` or `When(...).Require(...)`. `constraint.ForEach` accepts plain slices,
named slices, pointer slices, and pointers to named slices when the first argument
is a field selector. `goschema` validates the field is a list and that the body
parameter matches the element type.

Pointer slices derive `optional(list(T))` in Unobin syntax. Go-derived predicate
constraints use an explicit empty-list fallback, equivalent to
`@for-each: input.labels ?? []`. Hand-written `.ub` constraints must write that
fallback explicitly for optional lists; a bare `@for-each: input.labels` is
rejected when `labels` may be null. Library configuration structs use the same
constraints method model.

### String predicates

`IsMatch(field, pattern)` searches for a Go regular expression match. Use
`^` and `$` for a full-string match. An invalid pattern is a schema extraction
error. `IsFormat(field, format)` checks the syntax of a string. Select a
[language string format](../language/functions.md#string-predicates) with
a constant such as `constraint.FormatIP` or `constraint.FormatPositiveDuration`.
`constraint.FormatYAML` checks one YAML document using the same rules as
`@core.from-yaml`; it rejects document streams.

Both checks accept null. Pair them with `Present` or `NotEmpty` where the value
must be set. Nested selectors below missing objects read as null.

```go
constraint.Must(constraint.IsMatch(e.Name, "^[a-z][a-z0-9-]*$")).
    Message("name must start with a lowercase letter")
constraint.Must(constraint.IsFormat(e.Address, constraint.FormatIP)).
    Message("address must be an IPv4 or IPv6 address")
```

### Map iteration

`ForEach` checks lists and maps. A list callback takes its element type; a map
callback takes `constraint.MapEntry[T]`, with `Key string` and `Value T` for the
map's value type. Both fields refer to the same entry, so one predicate can
compare them. Plain maps, named maps, and their pointer forms are supported.
Null maps have no entries, so they pass per-entry checks. Require presence or a
minimum size separately if an empty map must fail.

```go
type TaggedFile struct {
    Tags *map[string]string
}

func (f TaggedFile) Constraints() []constraint.Constraint {
    return []constraint.Constraint{
        constraint.ForEach(f.Tags, func(entry constraint.MapEntry[string]) []constraint.Constraint {
            return []constraint.Constraint{
                constraint.Must(
                    constraint.IsMatch(entry.Key, "^[a-z][a-z0-9-]*$"),
                    constraint.NotEmpty(entry.Value),
                ),
                constraint.When(constraint.Equals(entry.Key, "environment")).
                    Require(constraint.OneOf(entry.Value, "development", "production")),
            }
        }),
    }
}
```

Each iteration body must be a function literal with one named parameter and a
single return of a constraint list. The parameter must be `MapEntry[T]` (or a
type alias) with `T` matching the map's value type. It must not reuse the receiver
name or an enclosing iteration's parameter name. Use `entry.Value.Field` for
fields of struct values and `ForEach(entry.Value, ...)` to iterate a list or map
value. Iterations can nest with other map or list iterations and refer to
enclosing fields and parameters. Map iteration permits only predicates
(`Must` and `When(...).Require(...)`), including inside nested list iterations.
Set constraints such as `ExactlyOneOf` are rejected within map iteration.
Attach `Message` to rules inside the body, not to the iteration itself.

### Computed predicates

Predicates accept computed operands. Use `Length`, `ByteLength`, `Remainder`,
`Lookup`, and `Sum` as values. Use `HasKey`, `HasItem`, and `IsUnique` as
conditions. Named Go constants can provide bounds, strings, or messages.

`Project(collection, func(T) any)` produces a list. Use it to extract values
for membership, uniqueness, and sums. `CountWhere(collection, func(T)
constraint.Condition)` counts entries that satisfy a condition. Both accept
list and map fields, with the same callback argument types and optional
collection behavior as `ForEach`. Each callback returns one expression.

```go
constraint.Must(constraint.IsUnique(
    constraint.Project(p.Volumes, func(v Volume) any { return v.Name }),
)).Message("volume names must be unique")
```

Use `Expr` for an input-only Unobin Boolean expression. Each `Bind` call names
a Go field the expression can read under `input`. The compiler checks the
expression using the selected field types and tracks the actual fields it
reads. `@core` functions are available.

```go
constraint.Must(constraint.Expr(
    "@core.all([for p in input.ports ?? []: p > 0])",
    constraint.Bind("ports", r.ListenPorts),
)).Message("listen ports must be positive")
```

### Library API compatibility

Libraries that use string predicates, map iteration, or computed predicates declare
`Compatibility: runtime.LibraryCompatibility{RequiredAPI: "1.1"}` in their
`Library()` return value. This lets tools that implement only API `1.0` reject
the library before schema extraction. YAML format constraints and constraints
using JSON/YAML conversion functions require API `1.2`. This applies to both
construct inputs and configuration, including predicates written with `Expr`.
The current implementation supports API `1.2` and accepts libraries that require
`1.0` or `1.1`. Existing libraries can keep their current requirement when they
do not use a newer contract. See
[Maintaining compatibility](libraries.md#maintaining-compatibility).

## Check timing

The compiler derives schemas and constraints from the selected library source
and checks values that are known at compile time. During compilation and
planning, native constraints can inspect known fields of partially resolved
objects and check list lengths while elements are pending. A check that
needs a pending value runs once that value resolves during planning or apply.

For a data source read during planning, resolved inputs and their defaults are
checked before the read. Invalid inputs produce constraint diagnostics without
calling the data source, including when related resources are unchanged.

At apply, the compiled factory resolves leaf inputs, applies their declared
defaults, and checks the native constraints before decoding inputs and calling
the leaf's lifecycle methods. These checks also run when applying a saved plan
and for resource steps with a `NoOp` decision. A violation stops that leaf before
its lifecycle call. Destroy does not recheck historical input constraints.

For checks that need live configuration or external state, set `Validate` on the
resource definition; see [Resources](resources.md#definition).

## Open objects

A struct with one exported `ub:",remain"` field defines an open object. Its
other exported fields define the typed contract. The remainder field stores
undeclared keys in the same object; it is not a property in the Unobin schema.
This capability requires library API `1.2`:

```go
func Library() *runtime.Library {
    return &runtime.Library{
        Compatibility: runtime.LibraryCompatibility{RequiredAPI: "1.2"},
    }
}

type ExtraFields map[string]any

type Metadata struct {
    Name  string         `ub:"name"`
    Extra map[string]any `ub:",remain"`
}

type Manifest struct {
    APIVersion string      `ub:"apiVersion"`
    Kind       string      `ub:"kind"`
    Metadata   Metadata    `ub:"metadata"`
    Extra      ExtraFields `ub:",remain"`
}
```

The extracted contract is:

```unobin
open(object({
  apiVersion: string
  kind: string
  metadata: open(object({ name: string }))
}))
```

Each nested struct determines its own openness. Open structs also work behind
pointers and in lists, maps, inputs, outputs, and configuration. A struct with
only remainder storage is `open(object({}))`.

Remainder storage must be a non-pointer map with string keys and empty-interface
values. Named maps, named string keys, named empty interfaces, and aliases are
accepted. The field must be exported and non-anonymous. Only `ub:",remain"` is
valid: it cannot have an explicit name, repeated options, or other options.
Invalid declarations fail even when the object has no extra values.

Decoding uses exact Unobin names. For example, `Kind` is an extra key when the
contract declares `kind`. A subsequent decode clears prior remainder entries
and uses nil storage if there are no extras. Encoding merges extras into the
containing object and returns an error if an extra key matches any declared
field, including an omitted optional field. Output roots also reject extras
that conflict with declared input names.

Declared fields remain readable and checked. Extra expressions contribute
references and dependencies, and their values are preserved, but Unobin cannot
select individual extra fields. To use a complete manifest, pass or export the
containing object. Selectors for defaults, constraints, and replacement rules
must target declared fields rather than remainder storage. Comparing a whole
object includes its extras. Sensitivity on a containing field includes all of
its extra values.

Direct Go callers can use `runtime.Decode` or `ub.Unmarshal` to populate open
structs and `ub.Marshal` to encode them without an extra wrapper. Runtime
conversion preserves native values without JSON conversion.
