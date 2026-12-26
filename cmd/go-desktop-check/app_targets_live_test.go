package main

import (
	"context"
	"os"
	"testing"
)

// The test executable also acts as the exact fixture child. Tests never open a
// real user's desktop by default; the live check requires an owned test session.
func TestMain(m *testing.M) {
	if len(os.Args) == 4 && os.Args[1] == "--owned-app-fixture" {
		if err := ownedAppFixture(os.Args[2], os.Args[3]); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestOwnedAppProbeLive(t *testing.T) {
	if os.Getenv("GO_DESKTOP_TEST_OWNED_APP") != "1" {
		t.Skip("requires disposable owned desktop fixture")
	}
	out := t.TempDir()
	if path := os.Getenv("GO_DESKTOP_TEST_OWNED_APP_EVIDENCE"); path != "" {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
		out = path
	}
	r := appProbe(context.Background(), out, true)
	t.Logf("%+v", r)
	for name, value := range map[string]string{"capture": r.Capture, "keyboard": r.Input, "pointer": r.Pointer, "independence": r.Independent, "lifecycle": r.Lifecycle} {
		if len(value) < 4 || value[:4] != "PASS" {
			t.Errorf("%s: %s", name, value)
		}
	}
	if r.Error != "" {
		t.Fatal(r.Error)
	}
}
