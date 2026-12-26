# Pinned RDP server wire engine subset

Upstream: github.com/tailscale/yardparty, commit ce34d7116e86 (2026-12-19).
Original BSD-3-Clause license and source copyright headers retained. Only the
protocol engine is included, not the upstream platform capture, process,
desktop, or networking management. The engine is internal to the optional
go-desktop RDP module (no transitive Go replace directive). Public types are
aliases of the pinned upstream types to keep existing adapters compatible.
P21 changes: explicit GFX AVC420 encoder hook, guarded pointer reactivation,
bounded and explicit codec fallback; optional rich CLIPRDR text+PNG/DIB, one outstanding request and validation before decode. Keep this delta small and review upstream
changes before rebase. No user hosts or credentials in tests.
