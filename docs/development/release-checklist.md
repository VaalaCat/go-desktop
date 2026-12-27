# Release checklist

## Prepare the release

- [ ] Set [`VERSION`](../../VERSION) to the release tag. Replace the Unreleased
  heading in [`CHANGELOG.md`](../../CHANGELOG.md) with the version and release
  date (`YYYY-MM-DD`), or add the date to the prepared version heading. Check
  that first-party module requirements and workspace replacements refer to the
  intended versions.
- [ ] Review [`THIRD_PARTY_NOTICES.md`](../../THIRD_PARTY_NOTICES.md) against
  the source, dependencies, and assets being shipped. Check
  [`assets/brand/README.md`](../../assets/brand/README.md) for attribution and
  confirm permission to publish the adapted brand artwork. The source code's
  MIT license does not replace third-party terms.
- [ ] Enable **Private Vulnerability Reporting** in the public GitHub
  repository settings and confirm that [`SECURITY.md`](../../SECURITY.md)
  directs reporters to that private channel.
- [ ] Run `scripts/test.sh -count=1` and `scripts/release-rehearsal.sh` from the
  root of a clean release checkout. The rehearsal archives the files on
  disk, then resolves all publishable modules from a temporary proxy with a
  clean module cache, `GOWORK=off`, and no consumer `replace` directives. It
  also verifies a versioned CLI installation.
- [ ] Run `bash scripts/build-release.sh --all` to build the six self-contained
  binaries for Linux, macOS, and Windows on amd64 and arm64. The script calls
  `build-web.sh --embed` to stage the nine Web runtime assets. Check
  `dist/release/SHA256SUMS.txt` and smoke-test the embedded viewer on a supported
  host. Cross-compilation does not verify native desktop access.

## Tag and publish

- [ ] Confirm that the publication remote points to the intended public GitHub
  repository. Review the files and history reachable from `main` and the
  release tags. Only push `main` and explicitly named official release tag
  refs. Never push local backup branches containing old logs or screenshots,
  such as `backup/main-before-squash` or `perf/framestore`. Do not use `--all`,
  `--mirror`, or `--tags`.
- [ ] On the reviewed `main` release commit, run `scripts/tag-release.sh` to
  print the annotated tag commands and the two tag pushes. Review the output
  before running the commands. The root uses `vX.Y.Z`; publishable nested
  modules use path-prefixed tags such as `protocol/rdp/vX.Y.Z`. Example
  modules are not tagged.
- [ ] Push the reviewed `main` commit first. Then push the nested module tags
  together, and push the root `vX.Y.Z` tag separately to trigger the automatic
  release. Never move a published tag; fix it in a new release.
- [ ] Verify that the [Release single binaries workflow](../../.github/workflows/release.yml)
  attaches the six binaries and `SHA256SUMS.txt` to the GitHub Release. To run
  it manually, enter the existing release tag in the `tag` input. The workflow
  checks out that tag and builds and uploads artifacts for it.
- [ ] In a fresh consumer outside the checkout, with `GOWORK=off` and no
  replacements, run `go get github.com/VaalaCat/go-desktop@vX.Y.Z` and repeat
  the import and CLI installation checks against the public module versions.
