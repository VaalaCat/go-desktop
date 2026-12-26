# go-desktop command

The CLI links native SDK providers, the RDP server, and optional hardware video
providers without adding dependencies to programs that import the root SDK.

## Get a binary

Download the binary for your platform from
[GitHub Releases](https://github.com/VaalaCat/go-desktop/releases), or build
from the workspace root with Go 1.27.4 or later:

```sh
bash scripts/build-release.sh        # Host binary: dist/release/go-desktop[.exe]
bash scripts/build-release.sh --all  # Six binaries and SHA256SUMS.txt
```

The release targets Linux, macOS, and Windows on amd64 and arm64. The script
builds the CLI with `CGO_ENABLED=0` and `-tags embedweb`, so each binary contains
its own Web viewer and WASM runtime. Nothing else needs to run beside it.

`CGO_ENABLED=0 go install github.com/VaalaCat/go-desktop/cmd/go-desktop@v0.1.0`
installs the CLI from the tagged module without embedded assets. To use the
browser viewer with a non-embedded executable, build a matching Web directory
with `bash scripts/build-quickstart.sh` and pass it with `--web-dir`.

## Run

```sh
go-desktop serve             # Local desktop, Web + VNC + RDP
go-desktop serve --synthetic # Interactive demo; no real desktop access
go-desktop serve --protocol vnc --http 127.0.0.1:6080 --vnc-listen 127.0.0.1:5900 --view-only
go-desktop serve --help
```

By default `serve` listens on `0.0.0.0` on ports `6080`, `5900`, and `3389`, with
no password and remote control enabled where supported. See the
[quickstart](../../docs/guides/quickstart.md) for local-only and password-protected
usage. For Native Session, use `native-stdio` / `capture-stdio`; `serve` does
not expose a Native Session listener. See the
[configuration guide](../../docs/guides/cli-configuration.md) for the flags and
configuration sources each command supports.
