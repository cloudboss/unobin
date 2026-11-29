# Builtin functions

Builtin functions live under `@core`.

| Function | Meaning |
| --- | --- |
| `@core.join(list, sep)` | Join scalar list elements with a separator. |
| `@core.to-json(value)` | Render compact JSON. |
| `@core.to-yaml(value)` | Render YAML. |
| `@core.from-json(text)` | Parse one JSON document and return `opaque`. |
| `@core.from-yaml(text)` | Parse one YAML document and return `opaque`. |
| `@core.from-yaml-all(text)` | Parse a multi-document YAML stream and return `list(opaque)`. |
| `@core.b64-encode(string \| bytes)` | Base64-encode a string or bytes. |
| `@core.b64-decode(string)` | Base64-decode a string. |
| `@core.range(n)` | Return integers from `0` through `n - 1`. |
| `@core.length(value)` | Return the length of a string, list, or map. |
| `@core.all(list(boolean))` | Return true when every element is true. |
| `@core.any(list(boolean))` | Return true when at least one element is true. |
| `@core.is-match(value, pattern)` | Match a string against a Go regular expression. |
| `@core.is-format(value, format)` | Check a string against a named format. |
| `@core.byte-length(value)` | Count bytes in a string or bytes. |
| `@core.remainder(value, divisor)` | Return the integer remainder. |
| `@core.lookup(collection, key)` | Read a list index or map key, returning null for a missing entry. |
| `@core.has-key(map, key)` | Test whether a map contains a key, including keys with null values. |
| `@core.has-item(list, value)` | Check membership in a list of scalar values. |
| `@core.is-unique(list)` | Check whether the scalar values in a list are distinct. |
| `@core.sum(list)` | Add numeric list elements and check integer overflow. |
| `@core.merge(objects...)` | Merge objects left to right. |
| `@core.to-integer(value)` | Convert a number or numeric string to an integer. |
| `@core.to-number(value)` | Convert an integer or numeric string to a number. |
| `@core.to-string(value)` | Render a scalar as text. |
| `@core.to-boolean(value)` | Convert true, false, or their string forms to a boolean. |

Calls are qualified:

```
@core.length(input.names)
@core.join(input.names, ',')
```

Go libraries can also export functions. Call them with the import alias:

```
net.cidr-host(input.cidr, 10)
```

Function calls run inline during expression evaluation. They do not create state nodes.

## String predicates

Both predicates accept a string or null. Null passes. Use a presence rule when
the field must be set.

`@core.is-match(value, pattern)` searches for a Go regular expression match.
Use `^` and `$` for a full-string match. An invalid pattern returns false for a
string value.

`@core.is-format(value, format)` accepts the constant format names below.
Malformed values return false, and unknown format names produce a schema error.

| Format | Check |
| --- | --- |
| `regex` | Valid Go regular expression syntax. |
| `ip` | IPv4 or IPv6 address. |
| `cidr` | IPv4 or IPv6 prefix. Host bits may be set. |
| `base64` | Standard padded base64. |
| `positive-duration` | Go duration greater than zero. |
| `date-time` | RFC3339 date and time. |
| `json` | Valid JSON text. |
| `yaml` | One YAML document accepted by `from-yaml`. |
| `int64` | Base-10 signed 64-bit integer text. Signs and leading zeros are allowed. |

## JSON and YAML conversion

The parsing functions require a string argument containing JSON or YAML text. Each document
in that text may represent an object, list, scalar, or null. Invalid documents produce
evaluation errors. The text `'null'` produces a successful null value; passing null instead
of a string is a type error.

`from-json` and `from-yaml` return `opaque`. The result can be passed to an opaque library
input or serialized again. Reading fields, iterating the value, or assigning it to a typed
input requires a declared type and is rejected for an opaque result.

```ub
locals: {
  manifest: @core.from-yaml(input.manifest-yaml)
  json: @core.to-json(local.manifest)
}
```

`from-yaml-all` parses a YAML stream containing multiple documents, typically separated by
`---`, such as a Kubernetes manifest bundle. It returns their values as `list(opaque)` in
document order. An empty or comments-only stream produces `[]`. Explicit empty documents
produce null elements. An invalid document fails the entire call. The returned list can be
iterated to pass each manifest to a library. `from-yaml` requires exactly one document.

To iterate over the returned documents with `@for-each`, the list can be converted to a map:

```ub
locals: {
  manifests: {
    for i, manifest in @core.from-yaml-all(input.manifests-yaml):
      @core.to-string(i) => manifest
  }
}
```

Both parsers reject duplicate keys. YAML mappings require string keys. YAML scalar values
use Core resolution: plain `yes`, `no`, and dates remain strings; booleans, nulls, and numeric
values become the corresponding Unobin values. Ordinary aliases are expanded; cycles,
unsupported tags, non-finite numbers, and excessive expansion are rejected. A plain `<<`
key remains a string key and does not merge mappings.

Integer tokens must fit signed 64-bit integers. Decimal and exponent forms use finite
binary64 numbers, with their usual precision limits. Numeric overflow and underflow are
errors. Negative zero is preserved. Parsing has size, nesting, and value-count limits.

`to-json` produces compact JSON with sorted keys and no final newline. `to-yaml` produces
YAML with sorted keys, two-space indentation, and one final newline. Serializers reject
unsupported values such as bytes and non-finite numbers. Comments, anchors, and original
formatting are not preserved. Conversion functions retain input sensitivity.

## Collection checks

`lookup`, `has-key`, `has-item`, `is-unique`, and `sum` treat a null collection
as empty. `has-item` and `is-unique` use the equality rules of `==`. Use a
comprehension to derive scalar values from a collection of objects.

```ub
@core.is-unique([for v in input.volumes ?? []: v.name])
@core.length([for n in input.weights ?? []: n when n > 0]) <= 1
```

`remainder` returns null if either argument is null. An integer divisor of
zero produces an error.
