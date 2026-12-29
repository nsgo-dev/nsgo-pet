package pet

import (
	"fmt"
	"io/fs"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nsgo-dev/nsgo/core"
)

// sheet says whether the clip is a sprite sheet, an image of its frames side by side, rather than a video.
func (r Rule) sheet() bool { return r.Frames > 0 }

// pace is how long each of a sheet's frames shows.
func (r Rule) pace() time.Duration { return time.Duration(r.FrameMs) * time.Millisecond }

// steps is how many frames a sheet shows before it ends.
func (r Rule) steps() int { return r.Frames * max(r.Repeat, 1) }

// motion is how long a sheet's frames move, without the rest after them.
func (r Rule) motion() time.Duration { return r.pace() * time.Duration(r.steps()) }

// checkSheet reports a sheet that cannot play.
func (r Rule) checkSheet() error {
	switch {
	case r.Frames == 0:
		return nil
	case r.Frames < 0 || r.FrameMs <= 0 || r.RestMs < 0 || r.Repeat < 0:
		return fmt.Errorf("animations.json: %q needs positive Frames and FrameMs, and no negative RestMs or Repeat", r.ID)
	case r.Still < 0 || r.Still >= r.Frames:
		return fmt.Errorf("animations.json: %q has no frame %d to hold still on", r.ID, r.Still)
	}
	return nil
}

type fallbackCacheEntry struct {
	pack  *Pack
	cache *sheetCache
}

var (
	fallbackArtSnap atomic.Pointer[[]fallbackCacheEntry]
	fallbackArtMu   sync.Mutex
)

func fallbackSheetCache(p *Pack) *sheetCache {
	if s := fallbackArtSnap.Load(); s != nil {
		for _, e := range *s {
			if e.pack == p {
				return e.cache
			}
		}
	}
	fallbackArtMu.Lock()
	defer fallbackArtMu.Unlock()
	var old []fallbackCacheEntry
	if s := fallbackArtSnap.Load(); s != nil {
		old = *s
		for _, e := range old {
			if e.pack == p {
				return e.cache
			}
		}
	}
	c := &sheetCache{}
	next := make([]fallbackCacheEntry, len(old)+1)
	copy(next, old)
	next[len(old)] = fallbackCacheEntry{pack: p, cache: c}
	fallbackArtSnap.Store(&next)
	return c
}

func (s *sheetSnap) lookup(name string) ([]byte, bool) {
	if s.byName != nil {
		d, ok := s.byName[name]
		return d, ok
	}
	for _, e := range s.entries {
		if e.name == name {
			return e.data, true
		}
	}
	return nil, false
}

// image is the sheet at src, a path as clipSource gives it.
func (p *Pack) image(src string) core.ImageSource {
	if p.art == nil || src == "" {
		return core.ImageSource{URI: src}
	}
	cache := p.artCache
	if cache == nil {
		cache = fallbackSheetCache(p)
	}
	name := strings.TrimPrefix(src, "/sheets/")
	if snap := cache.snap.Load(); snap != nil {
		if data, ok := snap.lookup(name); ok {
			return core.ImageSource{Data: data}
		}
	}
	data, err := fs.ReadFile(p.art, name)
	if err != nil {
		log.Printf("clip %s: %v", src, err)
		return core.ImageSource{}
	}
	cache.mu.Lock()
	old := cache.snap.Load()
	if old != nil {
		if existing, exists := old.lookup(name); exists {
			cache.mu.Unlock()
			return core.ImageSource{Data: existing}
		}
	}
	var oldEntries []sheetEntry
	if old != nil {
		oldEntries = old.entries
	}
	nextEntries := make([]sheetEntry, len(oldEntries)+1)
	copy(nextEntries, oldEntries)
	nextEntries[len(oldEntries)] = sheetEntry{name: name, data: data}
	next := &sheetSnap{entries: nextEntries}
	if len(nextEntries) > 16 {
		m := make(map[string][]byte, len(nextEntries))
		for _, e := range nextEntries {
			m[e.name] = e.data
		}
		next.byName = m
	}
	cache.snap.Store(next)
	cache.mu.Unlock()
	return core.ImageSource{Data: data}
}

// sheetView plays a sprite sheet over its parent's box, contained in it as a video is: a timer moves the image from frame to frame and nothing draws between them.
type sheetView struct {
	// clip is the sheet to play and where it is, a zero Rule for none.
	clip func() (Rule, string)
	pack *Pack
	// run plays the clip again from its start as it changes.
	run    func() int
	paused func() bool

	onLoad     func()
	onProgress func(position time.Duration)
	onEnd      func()
	testID     string
}

// Render implements core.Node.
func (v sheetView) Render(cx *core.Scope) core.Node {
	frame := core.NewSignal(cx, 0)
	source := core.NewMemo(cx, func() string { _, src := v.clip(); return src })
	frames := core.NewMemo(cx, func() int { r, _ := v.clip(); return max(r.Frames, 1) })
	// loaded is the source whose image is up: a clip starts with its first visible frame.
	loaded := core.NewSignal(cx, "")
	playing := core.NewMemo(cx, func() bool {
		return !v.paused() && loaded.Get() == source.Get() && cx.Env().Lifecycle() != core.LifecycleBackground
	})
	cx.Effect(func() {
		// A slot that showed a video since has let its image go, which loads again.
		if source.Get() == "" {
			loaded.Set("")
		}
	})
	type sheetRunner struct {
		frame      *core.Signal[int]
		onProgress func(time.Duration)
		onEnd      func()
		cx         *core.Scope
		pace       time.Duration
		rest       time.Duration
		steps      int
		frameCount int
		at, cur    int
		start      time.Time
		stepFn     func()
		endFn      func()
	}
	runner := &sheetRunner{
		frame:      frame,
		onProgress: v.onProgress,
		onEnd:      v.onEnd,
	}
	runner.endFn = func() {
		if runner.rest == 0 {
			runner.onEnd()
			return
		}
		runner.cx.AfterFunc(runner.rest, runner.onEnd)
	}
	runner.stepFn = func() {
		runner.at++
		// The clip rests on its first frame.
		runner.cur++
		if runner.cur == runner.frameCount {
			runner.cur = 0
		}
		runner.frame.Set(runner.cur)
		runner.onProgress(runner.pace * time.Duration(runner.at))
		if runner.at == runner.steps {
			runner.endFn()
			return
		}
		runner.cx.AfterFunc(max(runner.start.Add(runner.pace*time.Duration(runner.at+1)).Sub(runner.cx.Now()), 0), runner.stepFn)
	}
	cx.Effect(func() {
		r, _ := v.clip()
		v.run()
		// Where motion is reduced, the frame that says the clip by itself stands for as long as the clip would play.
		still := cx.Env().ReduceMotion()
		if still {
			frame.Set(r.Still)
		} else {
			frame.Set(0)
		}
		if !r.sheet() || !playing.Get() {
			return
		}
		runner.cx = cx
		runner.rest = time.Duration(r.RestMs) * time.Millisecond
		if still {
			cx.AfterFunc(r.motion(), runner.endFn)
			return
		}
		runner.pace = r.pace()
		runner.steps = r.steps()
		runner.frameCount = r.Frames
		runner.at, runner.cur = 0, 0
		// Each frame is due from the clip's start, so that late timers do not add up and slow the clip.
		runner.start = cx.Now()
		cx.AfterFunc(max(runner.start.Add(runner.pace).Sub(cx.Now()), 0), runner.stepFn)
	})
	box := core.NewSignal(cx, core.Size{})
	contained := func() core.Style {
		b, w, h := box.Get(), v.pack.Width, v.pack.Height
		scale := min(b.Width/w, b.Height/h)
		return core.Style{Width: core.Pt(w * scale), Height: core.Pt(h * scale), Left: core.Pt((b.Width - w*scale) / 2), Top: core.Pt((b.Height - h*scale) / 2)}
	}
	return core.View{PointerEvents: core.PointerEventsBoxNone, Style: fill(), OnLayout: func(b core.Bounds) { box.Set(b.Size) }, Children: []core.Node{core.View{
		PointerEvents: core.PointerEventsBoxNone, Style: core.Style{Position: core.Absolute, Overflow: core.Hidden}, StyleFunc: contained, Children: []core.Node{core.Image{
			SourceFunc: func() core.ImageSource { return v.pack.image(source.Get()) },
			ResizeMode: core.Stretch,
			// Faint edges and shadows let the pointer through.
			HitTestAlpha: .1,
			Style:        core.Style{Position: core.Absolute, Top: core.Pt(0), Height: core.Pct(100)},
			StyleFunc: func() core.Style {
				return core.Style{Width: core.Pct(100 * float32(frames.Get())), Left: core.Pct(-100 * float32(frame.Get()))}
			},
			OnLoad: func(core.Size) {
				loaded.Set(source.GetUntracked())
				v.onLoad()
			},
			OnError: func(err error) { log.Printf("clip %s: %v", source.GetUntracked(), err) },
			Label:   v.pack.Name,
			TestID:  v.testID,
		}}}}}
}
