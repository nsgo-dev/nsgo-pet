package pet

import (
	"context"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nsgo-dev/nsgo/core"
)

// NSGo refuses alpha video on Windows (internal/platform/windows/video.go): whether Media Foundation keeps the alpha of VP9 in WebM was never checked there, so its player reports VideoErrorAlphaUnsupported and asks the app to decode such clips itself. clipPlayer does that for the pet on Windows: it demuxes the WebM clip, decodes its color and alpha streams with libvpx on a goroutine of its own, and shows each frame in a core.Image through ImageSource.Pixels at the frame's time. It gives slot.view what core.Video gives it elsewhere: a load once the first picture is up, progress, the end, pausing and restarting.
// TODO(nsgo#862): once NSGo plays VP9-with-alpha WebM on Windows, go back to core.Video there and drop clipPlayer, libvpx and ebml-go https://github.com/nsgo-dev/nsgo/issues/862
type clipPlayer struct {
	cx *core.Scope
	// version counts the frames shown, the image's Version of shown.
	version *core.Signal[uint64]

	onLoad     func()
	onProgress func(position time.Duration)
	onEnd      func()
	onError    func(error)

	source string
	// cachedSource and cachedClip keep the demuxed clip for source so restart
	// (looping previews or replayed slots) avoids re-reading and re-demuxing.
	cachedSource string
	cachedClip   *clip
	// load counts the loads, so a frame a stopped decoder posted late is dropped.
	load   int
	cancel context.CancelFunc
	// free are the buffers the decoder may write the next frames into, ready the frames it decoded in order and that wait for their time.
	free      chan *image.RGBA
	ready     [clipBuffers]readyFrame
	readyHead int
	readyLen  int
	// shown is the buffer on screen, given back to the decoder once the next frame shows: the core copies a buffer in the commit that carries it, and a later frame replaces one that has not been committed yet.
	shown     *image.RGBA
	shownLoad int

	loaded, ended, decoded bool
	duration               time.Duration
	// playing is whether the clock runs: from start, the graph time of the clip's position 0, else held at position.
	paused, playing bool
	start           time.Time
	position        time.Duration
	lastProgress    time.Duration
	stopTimer       func() bool
	onTick          func()
	tickFn          func()

	// inbox hands decoded frames from the decoder goroutine to the UI scope
	// without allocating a closure per frame.
	inboxMu      sync.Mutex
	inbox        [clipBuffers * 2]inboxFrame
	inboxLen     int
	inboxPosted  bool
	drainInboxFn func()
}

type inboxFrame struct {
	load int
	at   time.Duration
	buf  *image.RGBA
}

type rgbaPoolEntry struct {
	w, h int
	pool *sync.Pool
}

var (
	rgbaPoolsSnap atomic.Pointer[[]rgbaPoolEntry]
	rgbaPoolsMu   sync.Mutex
)

func lookupRGBAPool(w, h int) *sync.Pool {
	if s := rgbaPoolsSnap.Load(); s != nil {
		for _, e := range *s {
			if e.w == w && e.h == h {
				return e.pool
			}
		}
	}
	return nil
}

func getOrCreateRGBAPool(w, h int) *sync.Pool {
	if p := lookupRGBAPool(w, h); p != nil {
		return p
	}
	rgbaPoolsMu.Lock()
	defer rgbaPoolsMu.Unlock()
	var old []rgbaPoolEntry
	if s := rgbaPoolsSnap.Load(); s != nil {
		old = *s
		for _, e := range old {
			if e.w == w && e.h == h {
				return e.pool
			}
		}
	}
	p := &sync.Pool{}
	next := make([]rgbaPoolEntry, len(old)+1)
	copy(next, old)
	next[len(old)] = rgbaPoolEntry{w: w, h: h, pool: p}
	rgbaPoolsSnap.Store(&next)
	return p
}

func getRGBABuf(w, h int) *image.RGBA {
	if p := lookupRGBAPool(w, h); p != nil {
		if buf, ok := p.Get().(*image.RGBA); ok {
			return buf
		}
	}
	return image.NewRGBA(image.Rect(0, 0, w, h))
}

func putRGBABuf(buf *image.RGBA) {
	if buf == nil {
		return
	}
	w, h := buf.Rect.Dx(), buf.Rect.Dy()
	if w <= 0 || h <= 0 {
		return
	}
	getOrCreateRGBAPool(w, h).Put(buf)
}

func drainRGBABufs(ch chan *image.RGBA) {
	if ch == nil {
		return
	}
	for {
		select {
		case buf := <-ch:
			putRGBABuf(buf)
		default:
			return
		}
	}
}

const (
	maxCachedClips = 16
	maxCachedBytes = 8 << 20
)

type cachedClipEntry struct {
	path    string
	size    int64
	modUnix int64
	clip    *clip
}

var demuxCache struct {
	mu      sync.Mutex
	entries []cachedClipEntry
	bytes   int64
}

func loadDemuxedClip(path string) (*clip, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	size := info.Size()
	modUnix := info.ModTime().UnixNano()

	demuxCache.mu.Lock()
	for i := len(demuxCache.entries) - 1; i >= 0; i-- {
		e := demuxCache.entries[i]
		if e.path == path && e.size == size && e.modUnix == modUnix {
			if i < len(demuxCache.entries)-1 {
				copy(demuxCache.entries[i:], demuxCache.entries[i+1:])
				demuxCache.entries[len(demuxCache.entries)-1] = e
			}
			demuxCache.mu.Unlock()
			return e.clip, nil
		}
	}
	demuxCache.mu.Unlock()

	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	c, err := demuxClip(data)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) <= maxCachedBytes {
		demuxCache.mu.Lock()
		for i := range demuxCache.entries {
			if demuxCache.entries[i].path == path {
				demuxCache.bytes -= demuxCache.entries[i].size
				copy(demuxCache.entries[i:], demuxCache.entries[i+1:])
				demuxCache.entries = demuxCache.entries[:len(demuxCache.entries)-1]
				break
			}
		}
		for len(demuxCache.entries) > 0 && (len(demuxCache.entries) >= maxCachedClips || demuxCache.bytes+int64(len(data)) > maxCachedBytes) {
			demuxCache.bytes -= demuxCache.entries[0].size
			copy(demuxCache.entries, demuxCache.entries[1:])
			demuxCache.entries[len(demuxCache.entries)-1] = cachedClipEntry{}
			demuxCache.entries = demuxCache.entries[:len(demuxCache.entries)-1]
		}
		demuxCache.entries = append(demuxCache.entries, cachedClipEntry{
			path:    path,
			size:    int64(len(data)),
			modUnix: modUnix,
			clip:    c,
		})
		demuxCache.bytes += int64(len(data))
		demuxCache.mu.Unlock()
	}
	return c, nil
}

// readyFrame is a decoded frame and when it shows.
type readyFrame struct {
	at  time.Duration
	buf *image.RGBA
}

// clipBuffers is how many frames the decoder may be ahead of the screen, the one shown included.
const clipBuffers = 3

// clipProgressInterval is how often a playing clip reports its position, as slot.view asks of core.Video.
const clipProgressInterval = 33 * time.Millisecond

// clipView is the player of slot.view and ClipView on Windows: an image, sized and styled as the video would be, that plays the clip src names and that its owner restarts through *player.
type clipView struct {
	src        func() string
	paused     func() bool
	style      func() core.Style
	onLoad     func()
	onProgress func(position time.Duration)
	onEnd      func()
	onError    func(error)
	player     **clipPlayer
	class      string
	label      string
	testID     string
}

// Render implements core.Node.
func (v clipView) Render(cx *core.Scope) core.Node {
	pl := &clipPlayer{cx: cx, version: core.NewSignal(cx, uint64(0)), onLoad: v.onLoad, onProgress: v.onProgress, onEnd: v.onEnd, onError: v.onError}
	pl.drainInboxFn = pl.drainInbox
	pl.tickFn = pl.tick
	*v.player = pl
	cx.Effect(func() { pl.open(v.src()) })
	cx.Effect(func() { pl.setPaused(v.paused()) })
	cx.Cleanup(func() {
		pl.stop()
		pl.cachedSource, pl.cachedClip = "", nil
	})
	frame := func() core.ImageSource {
		v := pl.version.Get()
		if pl.shown == nil {
			return core.ImageSource{}
		}
		return core.ImageSource{Pixels: pl.shown, Version: v}
	}
	return core.Image{SourceFunc: frame, ResizeMode: core.Contain, Class: v.class, StyleFunc: v.style, Label: v.label, TestID: v.testID}
}

// open starts playing source from its start, keeping the frame on screen until the first of source's shows.
func (pl *clipPlayer) open(source string) {
	pl.stop()
	pl.source = source
	pl.loaded, pl.ended, pl.decoded, pl.playing = false, false, false, false
	// The first tick reports the start.
	pl.position, pl.lastProgress, pl.duration = 0, -clipProgressInterval, 0
	pl.load++
	var cached *clip
	if source != "" && source == pl.cachedSource {
		cached = pl.cachedClip
	} else {
		pl.cachedSource, pl.cachedClip = "", nil
	}
	if source == "" {
		return
	}
	load := pl.load
	ctx, cancel := context.WithCancel(context.Background())
	pl.cancel = cancel
	pl.free = make(chan *image.RGBA, clipBuffers)
	go pl.decode(ctx, load, pl.free, source, clipPath(source), cached)
}

// restart plays the clip again from its start, as a seek to 0 does a video's.
func (pl *clipPlayer) restart() { pl.open(pl.source) }

// stop stops the decoder and the clock; the frame on screen stays.
func (pl *clipPlayer) stop() {
	pl.load++
	if pl.cancel != nil {
		pl.cancel()
		pl.cancel = nil
	}
	if pl.stopTimer != nil {
		pl.stopTimer()
		pl.stopTimer = nil
	}
	for i := range pl.ready {
		if pl.ready[i].buf != nil {
			putRGBABuf(pl.ready[i].buf)
		}
	}
	pl.ready = [clipBuffers]readyFrame{}
	pl.readyHead, pl.readyLen = 0, 0
	pl.inboxMu.Lock()
	for i := range pl.inboxLen {
		putRGBABuf(pl.inbox[i].buf)
		pl.inbox[i] = inboxFrame{}
	}
	pl.inboxLen = 0
	pl.inboxMu.Unlock()
	drainRGBABufs(pl.free)
	pl.free = nil
}

func (pl *clipPlayer) setPaused(paused bool) {
	if paused == pl.paused {
		return
	}
	pl.paused = paused
	if paused {
		pl.hold()
		return
	}
	pl.run()
}

// run starts the clock from the position it holds, once the first frame is up and while not paused.
func (pl *clipPlayer) run() {
	if pl.playing || pl.paused || !pl.loaded || pl.ended {
		return
	}
	pl.playing = true
	pl.start = pl.cx.Now().Add(-pl.position)
	// run may be called from the effect that follows paused: the first tick, which may call the slot's handlers and arms the timer, runs under the player's own scope instead, which keeps the timer when that effect runs again.
	if pl.tickFn == nil {
		pl.tickFn = pl.tick
	}
	pl.cx.Post(pl.tickFn)
}

// hold stops the clock at the position it reached.
func (pl *clipPlayer) hold() {
	if !pl.playing {
		return
	}
	pl.position = pl.now()
	pl.playing = false
	if pl.stopTimer != nil {
		pl.stopTimer()
		pl.stopTimer = nil
	}
}

// now is the clip's position.
func (pl *clipPlayer) now() time.Duration {
	if !pl.playing {
		return pl.position
	}
	return pl.cx.Now().Sub(pl.start)
}

// decode runs on a goroutine of its own: it reads and demuxes the clip (unless cached from an earlier load of the same source), then decodes its frames in order into the free buffers and posts each to the graph, until the clip ends or ctx is cancelled.
func (pl *clipPlayer) decode(ctx context.Context, load int, free chan *image.RGBA, source, path string, cached *clip) {
	defer drainRGBABufs(free)
	fail := func(err error) {
		pl.cx.Post(func() {
			if load == pl.load {
				pl.onError(fmt.Errorf("%s: %w", filepath.Base(path), err))
			}
		})
	}
	c := cached
	fresh := false
	if c == nil {
		var err error
		c, err = loadDemuxedClip(path)
		if err != nil {
			fail(err)
			return
		}
		fresh = true
	}
	color, err := newVP9Decoder()
	if err != nil {
		fail(err)
		return
	}
	defer color.close()
	var alpha *vp9Decoder
	defer func() {
		if alpha != nil {
			alpha.close()
		}
	}()
	for range clipBuffers {
		free <- getRGBABuf(c.width, c.height)
	}
	for i, f := range c.frames {
		var buf *image.RGBA
		select {
		case buf = <-free:
		case <-ctx.Done():
			return
		}
		p, ok, err := color.decode(f.color)
		if err != nil {
			putRGBABuf(buf)
			fail(fmt.Errorf("frame %d: %w", i, err))
			return
		}
		var a *yuvPlanes
		if f.alpha != nil {
			if alpha == nil {
				alpha, err = newVP9Decoder()
				if err != nil {
					putRGBABuf(buf)
					fail(err)
					return
				}
			}
			ap, aok, err := alpha.decode(f.alpha)
			if err != nil {
				putRGBABuf(buf)
				fail(fmt.Errorf("frame %d's alpha: %w", i, err))
				return
			}
			if aok && ap.width >= c.width && ap.height >= c.height {
				a = &ap
			}
		}
		if !ok || p.width < c.width || p.height < c.height {
			free <- buf
			continue
		}
		p.toRGBA(buf, a)
		if ctx.Err() != nil {
			putRGBABuf(buf)
			return
		}
		if fresh {
			cacheClip := c
			fresh = false
			pl.cx.Post(func() {
				if load == pl.load {
					pl.cachedSource, pl.cachedClip = source, cacheClip
				}
			})
		}
		pl.enqueueFrame(load, f.at, buf)
	}
	pl.cx.Post(func() {
		if load == pl.load {
			pl.decoded, pl.duration = true, c.duration
			pl.tick()
		}
	})
}

func (pl *clipPlayer) enqueueFrame(load int, at time.Duration, buf *image.RGBA) {
	pl.inboxMu.Lock()
	if pl.inboxLen >= len(pl.inbox) {
		pl.inboxMu.Unlock()
		pl.cx.Post(func() { pl.deliver(load, readyFrame{at: at, buf: buf}) })
		return
	}
	pl.inbox[pl.inboxLen] = inboxFrame{load: load, at: at, buf: buf}
	pl.inboxLen++
	needPost := !pl.inboxPosted
	pl.inboxPosted = true
	pl.inboxMu.Unlock()
	if needPost {
		fn := pl.drainInboxFn
		if fn == nil {
			fn = pl.drainInbox
		}
		pl.cx.Post(fn)
	}
}

func (pl *clipPlayer) drainInbox() {
	var batch [clipBuffers * 2]inboxFrame
	pl.inboxMu.Lock()
	n := pl.inboxLen
	copy(batch[:n], pl.inbox[:n])
	for i := range n {
		pl.inbox[i] = inboxFrame{}
	}
	pl.inboxLen = 0
	pl.inboxPosted = false
	pl.inboxMu.Unlock()
	for i := range n {
		f := batch[i]
		pl.deliver(f.load, readyFrame{at: f.at, buf: f.buf})
	}
}

// deliver takes a decoded frame on the graph: the first shows at once and loads the clip; the others wait for their time.
func (pl *clipPlayer) deliver(load int, f readyFrame) {
	if load != pl.load {
		putRGBABuf(f.buf)
		return
	}
	if !pl.loaded {
		pl.show(load, f.buf)
		pl.loaded = true
		pl.position = f.at
		pl.onLoad()
		pl.run()
		return
	}
	pl.ready[(pl.readyHead+pl.readyLen)%clipBuffers] = f
	pl.readyLen++
	// A frame that arrives while none waited may be due before the next report.
	if pl.playing && pl.readyLen == 1 {
		pl.tick()
	}
}

// show puts buf, a frame of load, on screen, and gives the buffer it replaces back to the decoder when that buffer is of the same load, or back to the pool when it belonged to an earlier load.
func (pl *clipPlayer) show(load int, buf *image.RGBA) {
	if old := pl.shown; old != nil {
		if pl.shownLoad == load {
			pl.free <- old
		} else {
			putRGBABuf(old)
		}
	}
	pl.shown, pl.shownLoad = buf, load
	pl.version.Set(pl.version.GetUntracked() + 1)
}

// tick shows the frames that are due, reports the position and the end, and arms the timer for the next frame or report.
func (pl *clipPlayer) tick() {
	if pl.stopTimer != nil {
		pl.stopTimer()
		pl.stopTimer = nil
	}
	if !pl.playing {
		return
	}
	pos := pl.now()
	// A decoder that falls behind skips to the latest frame that is due.
	for pl.readyLen > 0 && pl.ready[pl.readyHead].at <= pos {
		f := pl.ready[pl.readyHead]
		pl.ready[pl.readyHead] = readyFrame{}
		pl.readyHead = (pl.readyHead + 1) % clipBuffers
		pl.readyLen--
		pl.show(pl.load, f.buf)
	}
	if pl.decoded && pl.readyLen == 0 && pos >= pl.duration {
		pl.position, pl.playing, pl.ended = pl.duration, false, true
		pl.onProgress(pl.duration)
		pl.onEnd()
		return
	}
	if pos-pl.lastProgress >= clipProgressInterval {
		pl.lastProgress = pos
		pl.onProgress(pos)
	}
	next := pl.lastProgress + clipProgressInterval
	if pl.readyLen > 0 {
		next = min(next, pl.ready[pl.readyHead].at)
	} else if pl.decoded {
		next = min(next, pl.duration)
	}
	if pl.onTick == nil {
		pl.onTick = func() {
			pl.stopTimer = nil
			pl.tick()
		}
	}
	pl.stopTimer = pl.cx.AfterFunc(max(next-pos, time.Millisecond), pl.onTick)
}

// resourceRoot is the folder NSGo resolves "asset:" paths against on Windows and Linux, the executable's, where its packages put the host's resources; the tests point it at the app's resources in this repository.
var resourceRoot = func() string {
	exe, err := os.Executable()
	if err != nil {
		return "."
	}
	return filepath.Dir(exe)
}()

// clipPath is where a clip is on disk: an "asset:" clip under resourceRoot, the clip of a pack loaded from a directory (LoadDir) at its own path.
func clipPath(source string) string {
	rel, ok := strings.CutPrefix(source, "asset:")
	if !ok {
		return filepath.FromSlash(source)
	}
	return filepath.Join(resourceRoot, filepath.FromSlash(rel))
}
