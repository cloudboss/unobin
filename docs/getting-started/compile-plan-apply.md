# Compile, plan, apply

Compile writes a generated Go program. With `--build`, it also builds the factory executable.

The compiler records generated source and captured assets in `.unobin-generated.json`. Recompilation validates that ownership, removes obsolete generated UB packages and assets, and preserves unrelated files. Edits to owned source or collisions with authored files stop compilation before publication.

The compiler replaces `go.mod` and resets `go.sum` for the current imports.
A build then runs `go mod tidy`, verifies the selected dependencies, and computes
factory identity before publishing the executable. Generation without `--build`
reports no verified revision. Keep authored code in the source project.

A successful build records the executable name and its SHA-256 digest in
`.unobin-generated.json`. The compiler replaces an existing executable only
when its bytes match the record. It checks the file before generation and again
when publishing the build. A symlink, a modified executable, or a file with no
record stops the build.

For output from older compilers without a manifest or a recorded binary digest,
choose a fresh `-o` directory. If the source manifest exists, you can also move
the old executable aside before building.

From the factory source directory:

```
unobin compile \
  -o ./build \
  --build \
  --library-path github.com/example/appdeploy
```

`--profile full` is the default. `--profile local` includes local state and environment-key encryption without the built-in cloud state and encryption SDKs:

| Profile | State backends | Encryption types |
| --- | --- | --- |
| `full` | `local`, `s3`, `gcs` | `env-key`, `kms`, `gcp-kms`, `noop` |
| `local` | `local` | `env-key`, `noop` |

The profile selects built-in state and encryption implementations. Imported provider libraries retain their own dependencies. Stack files select among the implementations included in the binary; unavailable selections fail before state access. Use `schema state` to inspect the available types and configuration fields:

```
unobin compile --profile local -o ./build --build
./build/appdeploy schema state
./build/appdeploy schema state --format json
```

The revision includes the files recorded by the generator and the inputs Go selects
for the build. Changing profiles changes the verified revision. An unrelated,
build-excluded Go file in the output directory has no effect. Local module paths
are normalized for dependency resolution. When a package embeds a file, the
revision includes its exact bytes, even for an embedded `go.mod`. For locally
replaced Go modules that use cgo or SWIG, the revision includes recognized
native source, header, and archive files in that module plus local
`#include "..."` files resolved transitively within local modules. System
headers and external `-I` include directories outside local modules are not
tracked in the revision.

The output directory contains an executable named after the factory directory:

```
./build/appdeploy version
```

Generate a starter stack file from the factory input schema:

```
./build/appdeploy schema template -o dev.ub
```

Edit `dev.ub` and fill in the inputs:

```
stack: {
  factory: {
    inputs: {
      message: 'Hello from unobin'
      path:    '/tmp/unobin-greeting.txt'
    }
  }

  state: local {
    path: '.unobin/state'
  }

  encryption: noop {}
}
```

Pin `dev.ub` to the compiled factory binary, then plan and apply:

```
./build/appdeploy pin -c dev.ub
./build/appdeploy plan -c dev.ub -o plan.ubp
./build/appdeploy apply --allow-unencrypted-plan plan.ubp
```

Pass `--allow-unencrypted-plan` when the stack uses `encryption: noop {}`. When you configure an encrypting key source (`env-key`, `kms`, or `gcp-kms`), `plan` writes an encrypted plan file and `apply` runs without that flag.

Use `--ui` to watch apply in a browser:

```
./build/appdeploy apply --allow-unencrypted-plan --ui plan.ubp
```

Apply consumes a plan file so the command runs exactly what was reviewed. If source, inputs, state backend, or encryption settings change, compute a new plan.

For each destroy step, apply checks the resource address, library alias, library
path and resource type against the locked state. It also checks the public
configuration against the destroy plan before calling the provider for that
resource. If an endpoint changes, review a new plan. Temporary credentials
can rotate between plan and apply.
