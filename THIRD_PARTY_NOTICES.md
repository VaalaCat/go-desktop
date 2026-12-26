# Third-party source notices

go-desktop includes independently licensed, adapted source subsets alongside
ordinary Go module dependencies. Those files retain their upstream copyright
and license notices. The table lists source subsets included in this repository;
it is not a complete list of module dependencies.

| Local directory | Upstream provenance | Original terms |
|---|---|---|
| [RDP client wire](protocol/rdp/internal/clientwire/) | gen2brain/rdp v0.1.2; original casbin copyright headers | [Apache-2.0](protocol/rdp/internal/clientwire/LICENSE) |
| [RDP server wire](protocol/rdp/internal/yardwire/) | tailscale/yardparty, commit `ce34d7116e86` | [BSD-3-Clause](protocol/rdp/internal/yardwire/LICENSE) |
| [PipeWire](backend/wayland/portal/internal/pipewire/) | tailscale/yardparty, commit `ce34d7116e86`; Tailscale Inc. and contributors | [BSD-3-Clause](backend/wayland/portal/internal/pipewire/LICENSE) |
| [Media Foundation ABI](codec/h264/hwcodec/internal/mfapi/) | shibukawa/hwmediacodec v0.6.0 | [Apache-2.0](codec/h264/hwcodec/internal/mfapi/LICENSE), [NOTICE](codec/h264/hwcodec/internal/mfapi/NOTICE) |
| [VA codec/bitstream engine](codec/h264/hwcodec/internal/vaengine/) | shibukawa/hwmediacodec v0.6.0 | [Apache-2.0](codec/h264/hwcodec/internal/vaengine/LICENSE) |

The native pure-Go zlib decoder links klauspost/compress v1.18.1.
Include its [BSD-3-Clause license notice](licenses/klauspost-compress-1.18.1.txt)
when distributing SDK/command binaries.

Ordinary dependencies are versioned in each module's `go.mod` and `go.sum`.
Retain the applicable upstream notices when redistributing code or binaries.
Original go-desktop code uses the [MIT License](LICENSE); independently
licensed code retains its own terms. The mascot adapts Renee French’s Go
Gopher design (CC BY 4.0); see [artwork attribution](assets/brand/README.md).
The artwork is separate from the code license.
