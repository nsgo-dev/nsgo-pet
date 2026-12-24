package pet

import (
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
)

func TestDistance(t *testing.T) {
	f := desktop.WindowFrame{X: 1000, Y: 600, Move: true, Width: 170, Height: 200}
	for _, c := range []struct {
		x, y, want core.Points
		again      time.Duration
	}{{1085, 700, 0, 500 * time.Millisecond}, {960, 700, 40, 500 * time.Millisecond}, {910, 480, 150, 120 * time.Millisecond}, {400, 700, 600, 400 * time.Millisecond}, {1085, 5800, 5000, time.Second}} {
		d := distance(f, core.Point{X: c.x, Y: c.y})
		if d != c.want || lookAgain(d).Round(time.Millisecond) != c.again {
			t.Errorf("%v,%v is %v away, next look after %v; want %v, %v", c.x, c.y, d, lookAgain(d), c.want, c.again)
		}
	}
	if distance(desktop.WindowFrame{}, core.Point{X: 5}) != 0 {
		t.Error("a window whose place is unknown stops taking the pointer")
	}
}
