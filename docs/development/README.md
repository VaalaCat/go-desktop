# Development and testing

Use Go 1.27.4 or later for the full checkout. Run these commands from the
repository root with the checked-in [`go.work`](../../go.work) enabled.
Workspace replacements let first-party modules use the same local checkout;
published modules do not inherit them.

## Run tests

```sh
scripts/test.sh -count=1
CGO_ENABLED=0 go test ./protocol/session -run '^TestPreviewLostStaticCellWhileMotionContinues$' -count=1
CGO_ENABLED=0 go vet ./...
```

The test script runs `go test ./...` in every workspace module with CGO
disabled. Running `go test ./...` from the root covers only the root module.
Use `scripts/test.sh --core` to test that module alone without the workspace.
On a host with a supported Go race detector and a C compiler, run concurrent
paths separately, for example `CGO_ENABLED=1 go test -race ./protocol/session`.

## Build and contribute

```sh
CGO_ENABLED=0 go build ./...
bash scripts/build-web.sh
bash scripts/build-release.sh
```

`go build` compiles the root module packages. `build-web.sh` writes the browser
SDK, four type declarations, reference page, WASM, and matching Go runtime to
`dist/web/`. `build-release.sh` uses `build-web.sh --embed` to stage the nine
runtime assets and writes the self-contained host CLI to `dist/release/`.
Neither script starts a service or requests capture permissions. Cross-builds
check compilation, not native capture, input, or codec behavior.

Run `gofmt` on changed Go files, add tests for changed behavior, and exercise
any affected nested module. Use an isolated, authorized test desktop for
native checks. Share only sanitized results, not screenshots, clipboard data,
credentials, or other private data from a real desktop.

See the [benchmark guide](../../benchmarks/README.md) for performance testing
and the [predictive codec design](predictive-codec.md) for the exact encoder.

## Rehearse a release

Run `scripts/release-rehearsal.sh` before tagging. It stages the publishable
modules in a temporary local Go proxy, tests an unrelated consumer without a
workspace or `replace` directives, and installs and starts the CLI with
`--help`. It does not create or publish tags. See the
[release checklist](release-checklist.md) for the publication steps.
