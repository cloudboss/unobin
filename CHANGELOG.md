# Changelog

This changelog starts with v0.11.1. Earlier releases are listed in the [repository tags](https://github.com/cloudboss/unobin/tags).

## [Unreleased]

### Added

- Add `e2etest.WithBuildProfile` to configure the build profile used by compiled end-to-end test cases.

### Changed

- Ignore unrelated files in the factory output directory when computing the revision. It still includes generated files and sources selected by Go.
- Report integer overflow for addition, subtraction, multiplication, and negation, as for division and `@core.sum`.
- Reuse the last apply checkpoint when it already contains the final state and there are no root outputs.
- Plan independent instances of a repeated data source in parallel up to the worker limit. A named lock keeps the reads sequential.
- Use Go 1.27.5 for the CLI, factory builds, and benchmarks.
- A default on a nested library configuration field now applies only when its parent object exists. Set the parent to `{}` to use its child defaults. An omitted optional parent stays absent, and an omitted required parent without its own default produces an error.
- Reject unencrypted (`noop`) plans during `factory apply` by default; pass `--allow-unencrypted-plan` to apply them explicitly.
- Load GCS state backend and GCP KMS encrypter client options through `gcpcfg.Load`, honoring impersonation, workload identity, proxy, endpoint, and retry configuration.
- Remove descendant entries under composite scopes and prune dangling `depends-on` references during `factory state remove`.
- Enforce the `deterministic` flag in `pkg/e2etest` by running marked compiled cases twice and comparing normalized outputs.

### Fixed

- Fix a stack overflow in `compile --build` when the output directory has a trailing slash or starts with `./`.
- Protect handwritten executables during `compile --build`. Replacing a binary requires a matching digest in `.unobin-generated.json`. Use a fresh output directory for older builds without a recorded digest.
- Include the exact bytes of an embedded `go.mod` file in the factory revision.
- Apply `gcp.request-timeout` to Cloud Storage and Cloud KMS requests, including bucket setup and response downloads.
- Encode large finite floats with a decimal point so `ub.Unmarshal` can read them back.
- Reject a cached file whose permissions no longer match the saved asset path, even if its bytes have not changed.
- Return `-32002` for editor requests before initialization. Ignore early notifications except `exit`.
- Show each composite’s full declaration in the editor outline and select its name when navigating.
- Refresh asset digests when reopening a factory. Reuse parsed library files in editor lookups until a file changes.
- Use open `project.ub` and `project-lock.ub` text in the editor. Refresh factory diagnostics on edits and restore the saved versions on close.
- Reject locked dependency versions below the minimum in `project.ub` before checking, graphing, or compiling source.
- Use the same local replacement for dependency updates and locking. Keep the minimum version of the project that owns the import.
- Keep the first commit resolved for a release across all candidates tried by one `deps get` command.
- Visit each required version during dependency resolution. A lower version can require a newer release of another project, regardless of the order in which the projects are found.
- Include computed lookup keys and local references in action and resource dependencies. Limit a dependency to the matching instance only when every read uses its key.
- Keep composite arguments pending when they depend on a resource that will be replaced. Nested and repeated calls use the new ID during apply.
- Wait for retained resources to release a dependency before deleting it. A failed update prevents the deletion.
- Detect resource drift when a successful read adds or removes every output field. Retain empty output objects in saved plans and snapshots.
- Mask previous sensitive inputs and outputs in text plans when a field changes, disappears, or becomes public.
- Check the old alias when a resource lookup through a new alias misses, even when its configuration becomes available only during apply.
- Check each destroy step against the resource address and binding in state. Stop if the public library configuration differs from the destroy plan. Temporary credentials can still rotate.
- Read large plans and snapshots, including existing revisions. Reject excessive nesting before publishing a file and identify provider operations that finished before a state write failed.
- Report directory sync failures after publishing files. Refresh identifies its own state writes before releasing the lock.
- Stop before using a snapshot from another stack or a damaged current revision marker.
- Generated modules use the pinned Go toolchain version by default, including when a newer Go release builds the CLI.
- The editor uses unsaved UB library text for imports and updates open importers on edits and close.
- Factory builds refuse to replace scripts, symlinks, and unrelated binaries at the output path.
- Dependency locks include root directory assets, empty directories, and executable modes.
  Run `unobin deps sync` to update locks for UB dependencies that declare assets.
- Accept explicit null values for required `cfg.Null` configuration fields.
- Respect lookup timeouts and compare saved observations exactly, including empty results and large integer IDs.
- Plan and apply the same iteration keys, including empty maps and empty string keys. Rerun paired actions only for changed instances.
- Reduce execution time and total bytes allocated for sibling asset directories, repeated resources, and steps that share a lock.
  In the [collection benchmarks](benchmarks/results/collection-scaling/20261212T034552Z-collection-scaling/comparison.txt), archiving 1,024 sibling directories on one CPU uses 96% fewer bytes and makes 1.3% more allocations.
- Check iteration keys at every state move destination and preserve composite arguments when a moved lookup fails.
- Apply saved inputs and reject duplicate steps or missing managed resources before writing state.
- Keep the current snapshot in addition to the requested history and stop cleanup if the current revision is missing.
- Preserve sensitive output names during refresh and reject changes to resource identity during refresh and reconciliation.
- Refresh expired Tree-sitter download redirects after HTTP 618 failures in CI.
- Wait for complete browser capture files before checking compiled UI test results.
- Save library configuration defaults in plans and state so later plans compare against the values resources received.
- Enforce `KeyId` on AWS KMS decrypt requests, fix GCP KMS CRC32C checksum verification, and require `payload-type` when opening state envelopes.
- Reject path traversal and symlink escapes in state stores, stack names, remote refs, and asset capture.
- Persist resource deletion before creating the replacement during `Replace`, persist state after rerun actions finish, and skip redundant state writes for unchanged resources.
- Guard S3 lock release with `If-Match` ETags, harden local state locks and snapshot writes, bound GCS lock-holder lookups under cancellation, and cancel plan, refresh, state, and bucket bootstrap operations on OS signals.
- Fix cross-composite leaf and scope state moves, `@for-each` pairing, composite reconciliation, action rerun planning, triggers, sensitivity, nonpersistence, and `stateref` bracket-key escaping.
- Stop the runtime scheduler from busy-looping during drain and cancellation, and resolve assets before running `StableID` checks.
- Guard Go schema inspection and local/replaced dependency walks against cycles, skip unexported Go struct fields, preserve `ConfigurationOpen` on open configuration schemas, and retain multi-package versions during `deps sync`.
- Fix parser, formatter, typechecker, semantic check, codegen, gogen, `encoding/ub`, `structdecode`, `cfg`, and Tree-sitter edge cases, and render typed constants and variables in generated API docs.
- Prefer workspace `project.ub` `replace` directives over `project-lock.ub` in the language server, preserve caches across `.ub` edits, and fix joined diagnostics, UTF-16 positions, LSP framing, UI step counts, `$BROWSER` launching, and concurrent apply stderr writes.
- Release the KMS data-key cache lock during network RPCs, use metadata checks in GCS `SetCurrent`, memoize `tf.Adapter` provider schemas, stream build-input hashing, and skip unnecessary Go parsing during schema analysis.

## [0.14.0] - 2026-11-30

### Added

- Add Go SDK open objects through `ub:",remain"` storage, requiring library API `1.2`.

- Add `@core.to-yaml`, `@core.from-json`, `@core.from-yaml`, and `@core.from-yaml-all` for structured document conversion.
- Add the `yaml` string format and `constraint.FormatYAML` under library API `1.2`.
- Add `@persist: false` on primitive and composite data-source declarations to keep ephemeral read results and derived values out of saved plans and state snapshots.
- Add `allow-nonpersistent` configuration struct tags gated by library API `1.2`, with zero-based historical configuration decoding for `Prior.Configuration`.
- Add `@persist` key and boolean value completion for data-source declarations in the language server.

### Changed

- Advance plan and state snapshot formats to version `3` with tagged configuration projections, an independent composite scope catalog, and collapsed managed deletion dependencies. Existing format-2 plans and snapshots remain readable through compatibility adapters.

### Fixed

- Apply declared composite input defaults before evaluating internal nodes, outputs, and constraints.
- Restore Emacs syntax highlighting by generating valid Tree-sitter query predicates.
- Use a cached Tree-sitter CLI for Go grammar checks to avoid npm installation failures in CI.

## [0.13.2] - 2026-11-27

### Fixed

- Mask nested values selected from sensitive resource, data-source, and action fields in apply and output.

## [0.13.1] - 2026-11-24

### Fixed

- Check resolved resource, data-source, and action input types during planning and saved apply, including scalar values and mismatched containers.
- Reject fractional and overflowing values when decoding Go integer fields instead of silently truncating or wrapping them.

## [0.13.0] - 2026-11-22

### Added

- Add shared string and collection predicates, including `@core.is-match`, `@core.is-format`, `@core.has-key`, `@core.has-item`, and `@core.is-unique`. Go constraints can use computed operands and bound Unobin expressions.
- Add Go SDK constants for all formats accepted by `constraint.IsFormat`.
- Implement library API 1.1 for native constraints.

### Changed

- Extend `ForEach` in the Go SDK to support maps through `MapEntry[T]` callbacks exposing keys and values.
- Share asset resolution across builtin and Go execution boundaries.

### Fixed

- Preserve 64-bit integers when loading saved state so unchanged inputs do not plan a replacement because of rounding.
- Preserve negative zero in saved plans and state so an unchanged data-source response passes apply verification.
- Check required fields in evaluated Go resource, data source, and action inputs during planning and before apply operations, including replacement.
- Reject unknown fields in objects inside optional input collections during compilation, planning, and apply.
- Compare asset paths as logical strings and asset content by its bytes, including when the other operand is a byte list.
- Check resolved and defaulted data-source input constraints before planning reads, so lookup errors cannot mask constraint diagnostics.
- Check native constraints on known nested fields and list lengths during compilation and planning when other values in the same input are pending.
- Check list size limits when values are pending in lists forwarded through composites or built with projections and comprehensions.
- Check known keys and values in map comprehensions during planning when other values are pending.
- Preserve literal string escaping in extracted constraints and inherit constraint declarations through local and imported type aliases.
- Validate resolved and defaulted inputs during apply, including saved no-op plans and deferred resource decisions, before executing resource, data-source, or action operations. Historical state can still be destroyed when its inputs no longer satisfy current constraints.
- Keep plans bound to the exact state snapshot read during planning and reject stale plans after concurrent state changes.
- Recompute affected composite outputs and cached locals after reconciling resource outputs, including nested and for-each composites.
- Honor cancellation during S3 lock acquisition and bound lock-holder lookups after cancellation.
- Reject saved plans whose stack name does not match the runtime's state backend before acquiring a lock or writing state.

## [0.12.0] - 2026-10-07

> [!WARNING]
> This release contains breaking changes.
> - The state format has changed since v0.11.0.
> - The library API now has an internal versioning scheme.

### Added

- Add a changelog.
- Add test and release GitHub Actions workflows that integrate with the changelog for release notes.
- Enable bootstrapping of S3 and GCS state buckets. They can now be created on the first run if they don't exist.
- Declare independent library implementation APIs and check selected source before schema extraction and factory builds. Automatic dependency queries select the highest release whose final graph is compatible with the CLI.

### Changed

- Classify state entries by `category` and `composite` instead of `entry-kind`, including empty composite calls. Use the same classification in state list/show output. Earlier snapshots must be recreated.
- Move the `internal/e2etest` framework into `pkg/` for external library tests.
- Libraries now register typed resource definitions and receive prior target data through `runtime.Prior`. Existing libraries must be updated to include this change.
- Go library and configuration packages must declare their minimum implementation API in `Library().Compatibility`. Existing libraries must be updated to include this change.
- Enhance library resource replacement rules to use typed field selectors. Replacement rules can also now nest below top level fields.

### Fixed

- Avoid a panic when scanning object types with absent field declaration bodies.
- Remove obsolete owned UB packages and captured assets before building a factory. Reused output now resolves the same dependencies and factory identity as clean output. Earlier output directories require a fresh compilation destination.
- Preserve authored lifecycle implementations when regenerating Go libraries. Validate output ownership before publishing and remove only untouched obsolete lifecycle stubs.
- Reject saved plans after locally replaced Go implementation code changes. Factory identity includes linked source and build settings; replan after the first rebuild with this change.
- Keep sensitive values masked in destroy plans, including resources removed from configuration.
- Resolve resource decisions during apply when replacement or configuration rules depend on values that were unknown during planning.
- Keep dependent values pending until those resource decisions are resolved, including resources with empty outputs.

## [0.11.1] - 2026-09-06

### Changed

- Update the gRPC dependency.

### Fixed

- Preserve source locations in triple-string interpolation so imported libraries compile with accurate diagnostics.
- Defer composite outputs with unresolved inputs until apply can evaluate them.

[Unreleased]: https://github.com/cloudboss/unobin/compare/v0.14.0...HEAD
[0.14.0]: https://github.com/cloudboss/unobin/releases/tag/v0.14.0
[0.13.2]: https://github.com/cloudboss/unobin/releases/tag/v0.13.2
[0.13.1]: https://github.com/cloudboss/unobin/releases/tag/v0.13.1
[0.13.0]: https://github.com/cloudboss/unobin/releases/tag/v0.13.0
[0.12.0]: https://github.com/cloudboss/unobin/releases/tag/v0.12.0
[0.11.1]: https://github.com/cloudboss/unobin/releases/tag/v0.11.1
