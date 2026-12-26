# Contributing

go-desktop is a library. Prefer narrow composable interfaces, explicit
capability and ownership contracts and actual evidence over product features.

## Before writing code

- Review the [architecture](docs/architecture/README.md) and the
  [capability matrix](docs/capabilities.md).
- Identify the domain or optional module where the feature belongs.
- For protocol or OS interop changes, link the specification or primary API
  documentation; identify any compatibility-sensitive wire or ABI fields.
- Keep the SDK free of implicit authentication, networking, GUIs, permission
  bypasses and driver installation.

## Changes and tests

Use idiomatic Go, format with gofmt, document exported APIs, propagate errors
and cancellation, and keep platform code in appropriate build-tagged files.
Do not use CGO for ordinary SDK/runtime builds. Define buffer ownership,
resource cleanup and size limits. Do not add global mutable configuration
when a session-specific option suffices.

Test the actual entry point and include failure cases, malformed inputs,
partial I/O and relevant concurrency/lifetime checks. Use real hardware only
with permission; label simulated drivers and synthetic fixtures honestly.
For performance changes, include same-input baselines and exactness or quality
criteria. Read the [testing guide](docs/development/README.md).

A proposed change should describe motivation, tradeoffs, API/wire changes,
test commands, results and remaining limitations. Keep unrelated changes
separate. Update current guides for API changes and retain historical
benchmark context.

Contributions to the project must be compatible with the MIT license.
Do not submit third-party code without a compatible license and
attribution review.
