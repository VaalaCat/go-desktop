package darwin

import (
	"context"
	"github.com/VaalaCat/go-desktop/backend/internal/control"
	"github.com/VaalaCat/go-desktop/desktop"
	"image"
	"testing"
)

func TestInputDisplayRotationGeneration(t *testing.T) {
	size := image.Pt(1200, 1600)
	for _, rot := range []float64{0, 90, 180, 270, -90} {
		initial := inputDisplayState{geometry: control.Geometry{X: -600, Y: -100, W: 600, H: 800, Rotation: rot}, pixels: size, identity: [3]uint32{1, 2, 3}}
		now := initial
		now.geometry.X = -800
		g, e := validateInputDisplay(initial, now, size)
		if e != nil || g.Rotation != 0 || g.X != -800 || g.W != 600 {
			t.Fatal(rot, g, e)
		}
		now.geometry.Rotation += 180
		if _, e := validateInputDisplay(initial, now, size); e == nil {
			t.Fatal("180-degree change not rejected")
		}
		now = initial
		now.identity[2]++
		if _, e := validateInputDisplay(initial, now, size); e == nil {
			t.Fatal("identity change not rejected")
		}
		now = initial
		now.pixels = image.Pt(1600, 1200)
		if _, e := validateInputDisplay(initial, now, size); e == nil {
			t.Fatal("raw panel dimensions accepted")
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

	state := inputDisplayState{geometry: control.Geometry{X: -600, Y: -100, W: 600, H: 800, Rotation: 90}, pixels: size, identity: [3]uint32{1, 2, 3}}
	start := state
	layout := func() (control.Geometry, error) { return validateInputDisplay(start, state, size) }
	want := image.Pt(-550, 20)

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
	state.geometry.Rotation = 270
	if e := c.Input(ctx, event); e == nil || len(driver.points) != 1 {
		t.Fatal("stale rotated pointer injected", e, driver.points)
	}
}
