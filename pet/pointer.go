package pet

import (
	"math"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
)

// nearBy is how far from the window the pointer already counts as near, which gives a hand on its way to the pet time to arrive.
const nearBy core.Points = 48

// watchPointer has the window look for painted pixels under the pointer only while the pointer is near: looking runs a 60 Hz timer whether anyone is there, which costs more than all of a sheet's drawing. Far from the pointer the window takes none, and out of sight nothing looks for it either.
func (p *Pet) watchPointer() {
	mode := desktop.WindowPointerPainted
	set := func(m desktop.WindowPointerEvents) {
		if m != mode {
			mode = m
			desktop.SetWindowPointerEvents(p.cx, m)
		}
	}
	out := core.NewMemo(p.cx, func() bool { return p.cx.Env().Lifecycle() == core.LifecycleBackground })
	p.cx.Effect(func() {
		if out.Get() {
			set(desktop.WindowPointerNone)
			return
		}
		looking := true
		p.cx.Cleanup(func() { looking = false })
		getFrame := func() desktop.WindowFrame { return desktop.Frame(p.cx) }
		var look func()
		onCursor := func(at core.Point, ok bool) {
			if !looking {
				return
			}
			d := distance(core.Untracked(p.cx, getFrame), at)
			if ok && !p.dragging && d > nearBy {
				set(desktop.WindowPointerNone)
			} else {
				set(desktop.WindowPointerPainted)
			}
			// Where nothing says where the pointer is, the window goes on finding out by itself.
			if ok {
				p.cx.AfterFunc(lookAgain(d), look)
			}
		}
		look = func() {
			desktop.CursorPoint(p.cx, onCursor)
		}
		look()
	})
}

// distance is how far at is from the window, 0 on it and for a window whose frame is unknown.
func distance(f desktop.WindowFrame, at core.Point) core.Points {
	if f.Width <= 0 {
		return 0
	}
	dx := max(f.X-at.X, at.X-f.X-f.Width, 0)
	dy := max(f.Y-at.Y, at.Y-f.Y-f.Height, 0)
	if dx == 0 {
		return dy
	}
	if dy == 0 {
		return dx
	}
	return core.Points(math.Sqrt(float64(dx)*float64(dx) + float64(dy)*float64(dy)))
}

// lookAgain is when to look for the pointer next: the further it is, the longer it takes to come, and one that is here may stay a while.
func lookAgain(d core.Points) time.Duration {
	if d <= nearBy {
		return 500 * time.Millisecond
	}
	return min(max(time.Duration(d/1500*core.Points(time.Second)), 120*time.Millisecond), time.Second)
}
