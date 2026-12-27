---
title: Add a stream field
description: Every place a new stream field must reach.
type: how-to
audience: [developers]
---

A stream field is a key of `spec.Stream`, or of one of the structs inside it, such as `spec.Outputs`.
It is read from the config file and from the API, shown masked, compared when the config changes, inherited from a template, and documented.
A field that misses one of those places misbehaves in silence: an edit that is never applied, a secret shown in a response, or a template that does not pass it on.
This page lists them in the order to visit them.

## Before you begin

- A checkout that builds and passes `make test`. [Build from source](build-from-source.md) sets one up.
- The field's name, its type, its default, and the value that turns it off, if it has one.
- Which of the three outcomes of an edit the field needs: applied to the outputs in place, applied to the running pipeline, or a rebuild of the stream. The [config reference](../reference/config.md#applies-values) names them `outputs`, `live` and `rebuild`.

## Steps

### Declare and validate it

1. Add the field to its struct in `internal/spec/spec.go`. Give it a `json` tag and a `yaml` tag with the same name, and `omitempty` on both when it is optional, so that a stream reads the same in the config file and in the API.
2. Check its value in `Validate`, in `internal/spec/validate.go`. An error names the field by its path, as the others do.
3. If the field is a pointer, a slice or a map, copy it in `clone` and, for a slice or a map, make an empty one nil in `normal`, both in `spec.go`. `Resolve` must return a stream that shares nothing with its arguments.

### Keep a secret secret

Skip this section when the field holds no secret.

1. Mask it in `Stream.Redacted`, in `spec.go`, so that no response shows it.
2. Resolve the mask in `Stream.Unmask`, in `internal/spec/unmask.go`, so that a mask written back keeps the stored value.
3. Make `config.Mask` hide it in the config editor's text, by adding its key to `secretKeys` in `internal/config/mask.go`, and make `config.Unmask` resolve it.

### Decide how an edit applies

`spec.Diff`, in `internal/spec/diff.go`, compares two streams with `reflect.DeepEqual`, so it sees a new field without a change.
What it does with the change depends on where the field is:

- A field inside `outputs`, and `playback_policy`, give `ChangeOutputs`. Apply it in the supervisor's `reattach`, in `internal/stream/generation.go`, or the running stream never takes it.
- A field to apply to the running pipeline must be cleared in `Diff`'s live step, and applied by the supervisor's `applyLive`, in `internal/stream/live.go`. The step clears `inputs`, `audio_language`, `dvr`, `live`, the watermark and the audio's `gain_db` today.
- Any other field gives `ChangeRebuild`, which needs no code: the stream is rebuilt with the new value.

A field that nothing running reads, as `title` is, is cleared in `effective` instead and compared by `Stream.SameMetadata`, so that `Manager.plan` answers `metadata`.

If the field has a value that turns it off, fold that value into the field left out in `effective`, so that writing the off value changes nothing that runs.
Add rows to the tests of `diff_test.go` for each case.

### Inherit it from a template

A field inside an existing unit, such as a key of `outputs`, goes with its unit and needs nothing here.
A new top-level field is a unit of its own:

1. Add it to `spec.Template` in `internal/spec/template.go`, and to both `Template.units` and `Template.withUnits`. `Template.Redacted` is built on the two, so a unit left out of either comes back unmasked.
2. Take it from the template in `Resolve`, in `internal/spec/resolve.go`, when the stream leaves it out.
3. Add its row to `resolveUnits` in `internal/spec/resolve_test.go`, with a value unlike the one `tmplFull` writes.
4. Add it to X13, the inheritance ruling in the [cross-milestone rulings](https://github.com/ntt0601zcoder/open-streamer/blob/main/docs/superpowers/plans/2026-11-29-m6-cross-rulings.md), with its off value.

A field that must not be inherited, as `name`, `title` and `disabled` are not, goes in the `own` list of `TestResolveCoversEveryField` instead, with a comment that says why.

### Describe it in the API

1. Add the field to the matching schema of `internal/api/openapi.json`. `TestOpenAPIMatchesSpec` compares each schema with its Go struct.
2. Generate the API reference page again, and commit it:

   ```sh
   make docs-gen
   ```

### Document it

1. Add an entry for the key to [the config reference](../reference/config.md): `streams.` and the field's path, and `templates.` and its path when templates hold it, each with its type, its default and how an edit applies. Set it in that page's complete example too.
2. For a key of `outputs`, add it to [Outputs](../reference/outputs.md).
3. For a new unit, add it to [Inheritance](../reference/inheritance.md).
4. Add a line to `docs/releases/unreleased.md`.

## Check it worked

Run the tests of the packages the field touches, and the docs checks:

```sh
go test -race -count=1 ./internal/spec/ ./internal/config/ ./internal/api/ ./internal/stream/ ./docs/
```

These tests fail when a place is missed:

| Test | Package | What it catches |
|---|---|---|
| `TestResolveCoversEveryField` | `internal/spec` | A top-level field that is neither a unit of `Resolve` nor in the stream's own list. |
| `TestTemplateUnitsCarried` | `internal/spec` | A unit field of `Template` that `Template.units` or `Template.withUnits` does not carry. |
| `TestOpenAPIMatchesSpec` | `internal/api` | A field missing from, or left over in, the OpenAPI document. |
| `TestAPIReferenceUpToDate` | `docs` | An OpenAPI document changed without `make docs-gen`. |
| `TestConfigKeysDocumented` | `docs` | A key of the config file without an entry in the config reference, or an entry of a key that is gone. |
| `TestConfigExampleSetsEveryKey` | `docs` | A key that the config reference's complete example does not set. |
| `TestOutputsDocumented` | `docs` | A key of `outputs` that the outputs reference does not name. |
| `TestReattachCoversEveryOutput` | `internal/stream` | A field of `outputs` missing from the test's own list of the ones `reattach` knows. |
| `TestConfigSecretsMarked` | `docs` | A key that the config reference marks write-only and `config.Mask` shows, or the reverse. |

Two faults pass every test, so check them by hand:

- A field that `Diff` sends to `reattach` or to the live path, when nothing there applies it. `TestReattachCoversEveryOutput` only asks for its name. Edit the field on a running stream, and see the change take effect.
- A secret that `Stream.Redacted` or `Stream.Unmask` leaves out. Read the stream back from the API: it shows the mask. Write that answer back, and see that the stream still uses the stored secret.

## See also

- [Code conventions](code-conventions.md)
- [Packages](../reference/packages.md)
- [Inheritance](../reference/inheritance.md)
