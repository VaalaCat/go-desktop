This narrowly scoped private PipeWire wire client is derived from the BSD-3-Clause
code in github.com/tailscale/yardparty at ce34d7116e86 (pipewire/conn.go,
pipewire/pod.go, pipewire/stream.go, pipewire/pod_test.go). The original
license and copyright notices are retained. go-desktop maintains this local
version to own stream cancellation, mmap/SCM_RIGHTS lifetime, renegotiation,
and malformed-layout bounds. No RDP or Tailscale service code is included.
