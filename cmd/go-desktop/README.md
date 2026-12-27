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
calls `build-web.sh --embed`, then builds with `CGO_ENABLED=0` and `-tags embedweb`.
Each binary contains nine runtime assets: `index.html`, `viewer.js`, `viewer.css`,
`go-desktop-element.js`, `desktop-viewer.js`, `desktop-worker.js`, `input.js`,
`wasm_exec.js`, and `go-desktop-browser.wasm.gz`.
Nothing else needs to run beside it.

`CGO_ENABLED=0 go install github.com/VaalaCat/go-desktop/cmd/go-desktop@v0.1.0`
installs the CLI from the tagged module without embedded assets. To use the
browser viewer with a non-embedded executable, run `bash scripts/build-web.sh`
and pass `--web-dir dist/web` to `go-desktop serve`.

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
usage. The default Web page discovers its connection through `GET /api/info`
and connects to Native Session on `/session` with optional `/session/preview`.
Password-protected Native Web uses `POST /api/auth`. `/vnc` remains available
for RFB when enabled; `--protocol vnc` uses it in the Web page. Native Session
also runs over `native-stdio` / `capture-stdio` without a network listener.
See the [configuration guide](../../docs/guides/cli-configuration.md) for flags
and [browser SDK guide](../../web/README.md) for embedding.
