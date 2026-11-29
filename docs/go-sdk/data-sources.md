# Data sources

A data source reads external data and exposes outputs to expressions. It does not manage the external object.
It is implemented as an instance of the `runtime.TypedDataSource[Out, Config any]` interface.

The following is a `runtime.TypedDataSource[*ReadFileOutput, runtime.NoConfig]`:

```go
type ReadFile struct {
    Path string
}

type ReadFileOutput struct {
    Path    string
    Content string
    Size    int64
}

func (r *ReadFile) Read(ctx context.Context, cfg runtime.NoConfig) (*ReadFileOutput, error) {
    return readFile(r.Path)
}
```

Register it:

```go
DataSources: map[string]runtime.DataSourceRegistration{
    "read-file": runtime.MakeDataSource[ReadFile, *ReadFileOutput, runtime.NoConfig](),
}
```

A factory uses it under `data-sources:`:

```
data-sources: {
  source: files.read-file { path: input.path }
}

outputs: {
  content: { value: data-source.source.content }
}
```

Data sources can run during planning when their inputs are known. Their outputs can feed resources, actions, locals, constraints, and outputs.

## Nonpersistent data sources

Set `@persist: false` on a primitive or composite data-source declaration to keep its read results available only for the current operation and exclude them from saved plans and state snapshots. Omitting `@persist` or setting `@persist: true` keeps ordinary persisted data-source behavior.

```ub
data-sources: {
  session: auth.token {
    @persist: false
    key: input.session-key
  }
}

library-configs: {
  cloud: {
    region: input.region
    token: data-source.session.secret
  }
}
```

A nonpersistent data source uses its existing `Read` method and must be safe to call again across planning, apply, refresh, and destroy without leaving external state behind.

Values derived from a nonpersistent data source may flow only into:

- Locals and expression bindings inside the current evaluation.
- Inputs of other nonpersistent data sources.
- Library configuration fields marked with `allow-nonpersistent` (or descendants of a marked container).

The runtime rejects nonpersistent values in resource inputs, action inputs and `@trigger` expressions, persisted data-source inputs, persisted composite outputs, root outputs, `@for-each` iterables, and untagged library configuration fields.

Saved plans and snapshots omit temporary values while preserving sibling public fields. Applying a saved plan re-reads nonpersistent data sources fresh and rejects changes to saved public configuration fields.

When a composite data source uses `@persist: false`, state omits the composite data-source entry while keeping its scope binding and public arguments so managed children can still be refreshed, updated, moved, and destroyed. If a composite call is removed from source, surviving children reconstruct their scope from saved public arguments and run composite-local `@persist: false` lookups. If a surviving child requires a nonpersistent caller argument that was not saved, preparation fails before any mutation and names both the child and missing input.
