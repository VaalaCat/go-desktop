//go:build linux && !android

package nativebackend

import (
	"context"
	"errors"
	"testing"
)

func TestSelectionMatrix(t *testing.T) {
	for _, tc := range []struct {
		name        string
		opt         Options
		environment env
		direct      bool
		probeErr    error
		want        string
		probeCount  int
	}{
		{"x11", Options{}, env{session: "x11", desktop: "GNOME"}, false, nil, "x11", 0},
		{"explicit portal", Options{Backend: "portal"}, env{}, false, nil, "portal", 0},
		{"explicit direct", Options{Backend: "wayland"}, env{session: "wayland", desktop: "GNOME"}, false, nil, "wayland", 0},
		{"GNOME", Options{}, env{session: "wayland", display: "wayland-0", desktop: "ubuntu:GNOME"}, true, nil, "portal", 0},
		{"KDE", Options{}, env{session: "WAYLAND", display: "wayland-0", desktop: "KDE"}, true, nil, "portal", 0},
		{"Plasma session", Options{}, env{display: "wayland-0", desktopSession: "plasmawayland"}, true, nil, "portal", 0},
		{"wlroots direct", Options{}, env{display: "wayland-0", desktop: "sway"}, true, nil, "wayland", 1},
		{"unsupported capture or control", Options{Clipboard: true}, env{display: "wayland-0"}, false, nil, "portal", 1},
		{"strict cursor", Options{SeparateCursor: true}, env{display: "wayland-0", desktop: "sway"}, true, nil, "portal", 0},
		{"virtual", Options{ManagedVirtual: true}, env{display: "wayland-0"}, true, nil, "portal", 0},
		{"strict GPU", Options{NativeSurfaces: true}, env{display: "wayland-0"}, false, nil, "wayland", 0},
		{"explicit display", Options{DisplayID: "12"}, env{display: "wayland-0"}, false, nil, "wayland", 0},
		{"resize", Options{Resize: true}, env{display: "wayland-0"}, false, nil, "wayland", 0},
		{"discovery error", Options{}, env{display: "wayland-0"}, false, errors.New("denied"), "", 1},
		{"wayland no socket", Options{}, env{session: "wayland"}, false, nil, "portal", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			got, err := selectBackend(context.Background(), tc.opt, tc.environment, func(_ context.Context, opt Options) (bool, error) {
				calls++
				if opt != tc.opt {
					t.Fatal("options lost")
				}
				return tc.direct, tc.probeErr
			})
			if got != tc.want || calls != tc.probeCount || (err != nil) != (tc.probeErr != nil) {
				t.Fatalf("got=%q calls=%d err=%v", got, calls, err)
			}
		})
	}
}
