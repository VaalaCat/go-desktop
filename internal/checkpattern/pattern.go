// Package checkpattern implements a diagnostic-only visible terminal fixture.
// It deliberately requires matching chromatic transitions, not just any pixel
// change, to distinguish fresh capture from a stale cached screenshot.
package checkpattern

import (
	"fmt"
	"github.com/VaalaCat/go-desktop/frame"
	"io"
	"strings"
)

type Phase uint8

const (
	Magenta Phase = iota
	Green
	Cyan
)
const MinimumPixels = 256

func Begin(w io.Writer) { fmt.Fprint(w, "\x1b[?1049h\x1b[?25l") }
func End(w io.Writer)   { fmt.Fprint(w, "\x1b[0m\x1b[?25h\x1b[?1049l") }
func Paint(w io.Writer, p Phase) {
	color, label := "201", "A"
	switch p {
	case Green:
		color, label = "46", "B"
	case Cyan:
		color, label = "51", "C"
	}
	var output strings.Builder
	fmt.Fprintf(&output, "\x1b[0m\x1b[2J\x1b[Hgo-desktop automatic capture test %s\r\nKeep this terminal visible; no typing is needed.\r\n", label)
	for i := 0; i < 12; i++ {
		fmt.Fprintf(&output, "\x1b[48;5;%sm%s\x1b[0m\r\n", color, strings.Repeat(" ", 44))
	}
	// Send an entire phase as one write to minimize intermediate clears.
	io.WriteString(w, output.String())
}
func matches(p []byte, phase Phase) bool {
	b, g, r := int(p[0]), int(p[1]), int(p[2])
	if phase == Magenta {
		return r > 130 && b > 110 && r-g > 65 && b-g > 55
	}
	if phase == Cyan {
		return g > 130 && b > 130 && g-r > 65 && b-r > 55
	}
	return phase == Green && g > 130 && g-r > 65 && g-b > 55
}
func Count(b *frame.Buffer, phase Phase) int {
	if b == nil || b.Validate(0) != nil {
		return 0
	}
	n := 0
	for y := 0; y < b.Height; y++ {
		row := b.Row(y, 0, b.Width)
		for x := 0; x < len(row); x += 4 {
			if matches(row[x:x+4], phase) {
				n++
			}
		}
	}
	return n
}

// Transition counts pixels that changed from the magenta fixture to the green
// fixture at the same coordinates. Unrelated static pixels cannot satisfy it.
func Transition(a, b *frame.Buffer) int { return Between(a, b, Magenta, Green) }

// Between verifies an explicit transition at identical coordinates.
func Between(a, b *frame.Buffer, from, to Phase) int {
	if a == nil || b == nil || a.Validate(0) != nil || b.Validate(0) != nil || a.Bounds() != b.Bounds() {
		return 0
	}
	n := 0
	for y := 0; y < a.Height; y++ {
		ar, br := a.Row(y, 0, a.Width), b.Row(y, 0, b.Width)
		for x := 0; x < len(ar); x += 4 {
			if matches(ar[x:x+4], from) && matches(br[x:x+4], to) {
				n++
			}
		}
	}
	return n
}

// Introduced counts phase-colored pixels absent at the same coordinates in
// the pre-paint frame. A stale or already-magenta screen cannot pass phase A.
func Introduced(before, current *frame.Buffer, phase Phase) int {
	if before == nil || current == nil || before.Validate(0) != nil || current.Validate(0) != nil || before.Bounds() != current.Bounds() {
		return 0
	}
	n := 0
	for y := 0; y < before.Height; y++ {
		a, b := before.Row(y, 0, before.Width), current.Row(y, 0, current.Width)
		for x := 0; x < len(a); x += 4 {
			if !matches(a[x:x+4], phase) && matches(b[x:x+4], phase) {
				n++
			}
		}
	}
	return n
}

// IntroducedTransition restricts the A->B transition to positions that
// actually gained the A color relative to the pre-paint baseline.
func IntroducedTransition(before, a, b *frame.Buffer, from, to Phase) int {
	if before == nil || a == nil || b == nil || before.Validate(0) != nil || a.Validate(0) != nil || b.Validate(0) != nil || before.Bounds() != a.Bounds() || a.Bounds() != b.Bounds() {
		return 0
	}
	n := 0
	for y := 0; y < a.Height; y++ {
		br, ar, cr := before.Row(y, 0, before.Width), a.Row(y, 0, a.Width), b.Row(y, 0, b.Width)
		for x := 0; x < len(ar); x += 4 {
			if !matches(br[x:x+4], from) && matches(ar[x:x+4], from) && matches(cr[x:x+4], to) {
				n++
			}
		}
	}
	return n
}
