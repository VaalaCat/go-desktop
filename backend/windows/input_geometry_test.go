package windows

import (
	"context"
	"github.com/VaalaCat/go-desktop/backend/internal/control"
	"github.com/VaalaCat/go-desktop/desktop"
	"image"
	"testing"
)

func TestInputMonitorRotationGeneration(t *testing.T) {
	size := image.Pt(1200, 1600)
	for _, rot := range []uint32{0, 1, 2, 3} {
		initial := inputMonitorState{geometry: control.Geometry{X: -1200, W: 1200, H: 1600}, id: 12, name: "DISPLAY1", pixels: size, orientation: rot, orientationKnown: true}
		now := initial
		now.geometry.X = -1400
		g, e := validateInputMonitor(initial, now, size, true)
		if e != nil || g.Rotation != 0 || g.X != -1400 {
			t.Fatal(rot, g, e)
		}
		now.orientation = (rot + 2) % 4
		if _, e := validateInputMonitor(initial, now, size, true); e == nil {
			t.Fatal("180-degree change accepted")
		}
		now = initial
		now.id++
		if _, e := validateInputMonitor(initial, now, size, true); e == nil {
			t.Fatal("identity change accepted")
		}
		now = initial
		now.geometry.W = 600
		if _, e := validateInputMonitor(initial, now, size, true); e == nil {
			t.Fatal("scaled geometry accepted")
		}
		if rot != 0 {
			if _, e := validateInputMonitor(initial, initial, size, false); e == nil {
				t.Fatal("raw rotated source accepted")
			}
		}
	}
}

type recordingInput struct {
	control.Driver
	points []image.Point
}

func (d *recordingInput) Move(_ context.Context, p image.Point) error {
	d.points = append(d.points, p)
	return nil
}
func TestOrientedInputController(t *testing.T) {
	ctx := context.Background()
	size := image.Pt(1200, 1600)

	state := inputMonitorState{geometry: control.Geometry{X: -1200, Y: -100, W: 1200, H: 1600}, id: 1, name: "DISPLAY1", pixels: size, orientation: 1, orientationKnown: true}
	start := state
	layout := func() (control.Geometry, error) { return validateInputMonitor(start, state, size, true) }
	want := image.Pt(-1100, 140)

	initial, e := layout()
	if e != nil {
		t.Fatal(e)
	}
	driver := new(recordingInput)
	c := control.NewController(driver, size, initial, layout)
	event := desktop.Event{Kind: desktop.Pointer, Position: image.Pt(100, 240)}
	if e := c.Input(ctx, event); e != nil || len(driver.points) != 1 || driver.points[0] != want {
		t.Fatal(e, driver.points)
	}
	state.orientation = 3
	if e := c.Input(ctx, event); e == nil || len(driver.points) != 1 {
		t.Fatal("stale rotated pointer injected", e, driver.points)
	}
}
