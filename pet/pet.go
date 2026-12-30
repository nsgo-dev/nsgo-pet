// Package pet plays desktop pets on NSGo: a pack's clips, chosen by its rules in Big Blue Fish's format, in a window of the pet's own or in a view of the host's. It ships no pets: the host loads its packs with Load or LoadDir, and owns the windows, menus and lifecycle around them.
package pet

import (
	"log"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
)

// Options are how a host shows a pet.
type Options struct {
	// Window says the pet's scope is a window of its own, sized to the pet, as WindowOptions opens one: Start floats it above the other windows on every workspace and lets the pointer through outside the pet's body, walking clips and drags move it, and PlaceAtCorner puts it on the bottom right of the screen. Without it the pet is a view of its size in the host's layout, which plays every clip where it is.
	Window bool
	// Menu is what a right click on the pet shows; nil shows nothing.
	Menu func() []core.MenuItem
	// Context is what the clips' weights depend on besides the time, such as whether the user is coding or working; its Now is the clock's when zero. Nil reads whether an editor or a terminal is the app in front.
	Context func() Context
	// State names the clip that stands for what the host is doing, such as a build running, waiting or failed, "" for nothing: while it holds, the pet plays that clip over and over in place of its idles and events, and it changes at once as the signals State reads do. A clip the pack lacks counts as nothing.
	State func() string
	// OnPress runs as the user clicks the pet, beside its click reaction.
	OnPress func()
	// Label is what assistive technology calls the pet, which is then a button; nil leaves it out. It follows the signals it reads.
	Label func() string
	// Place is where the pet's window goes at the start, moved onto a screen when none holds it; nil is the corner, as PlaceAtCorner. As the screens change the pet comes back there, or as near as it shows. OnPlace hears where the user dragged it, for the host to save.
	Place   *core.Point
	OnPlace func(core.Point)
	// Rand chooses the clips; nil seeds one from the clock.
	Rand *rand.Rand
}

// WindowOptions are those of a window for pack's pet, for desktop.OpenWindow to open with Options.Window: its size, transparent, without a shadow or a taskbar entry, on every workspace and taking the pointer only where it draws.
func WindowOptions(pack *Pack) desktop.WindowOptions {
	return desktop.WindowOptions{
		Title: pack.Name, Width: pack.Width, Height: pack.Height,
		Transparent: true, NoShadow: true, SkipTaskbar: true,
		Workspaces: desktop.WindowWorkspacesAll, PointerEvents: desktop.WindowPointerPainted,
	}
}

// Pet is one pet playing in a scope.
type Pet struct {
	cx     *core.Scope
	pack   *Pack
	opts   Options
	policy *Policy
	rnd    *rand.Rand
	slots  [2]*slot
	// front is the slot that shows, pending the one loading the next clip, -1 for none.
	front, pending *core.Signal[int]

	phase        string
	nextEvent    time.Time
	lastDailyDay int32
	// state is the clip of the host's state, "" without one.
	state string
	// left runs once the exit clip ends, nil before Leave.
	left func()

	// move is the walk of a clip with a MoveKind, nil without one.
	move *movement
	// dragging is whether the user holds the pet.
	dragging bool
	// dropped is where the drag moved the window last, which the platform may not have reported back yet, nil before it moved.
	dropped    *core.Point
	droppedPos core.Point
	// from is where the window was as the user took hold of the pet, and grab where on the screen that was.
	from, grab core.Point
	// at is where the window was last sent.
	at core.Point
	// home is where the host or the user put the window, also while its screen is gone, nil for the corner.
	home    *core.Point
	homePos core.Point
	// clipSources caches resolved clip source paths for sourceOS.
	sourceOS    core.OS
	clipSources map[string]string
}

// movement walks the window from start to end while a clip with a MoveKind plays, and back to origin after.
type movement struct {
	rule       Rule
	origin     core.Point
	start, end core.Points
	lead       float64
	invSpan    float64
	lastX      core.Points
	hasLastX   bool
	mirrored   bool
}

// New makes pack's pet in cx, which View shows and Start begins.
func New(cx *core.Scope, pack *Pack, opts Options) *Pet {
	rnd := opts.Rand
	if rnd == nil {
		rnd = rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 0x706574))
	}
	p := &Pet{cx: cx, pack: pack, opts: opts, policy: pack.Policy, rnd: rnd, front: core.NewSignal(cx, 0), pending: core.NewSignal(cx, -1)}
	for i := range p.slots {
		p.slots[i] = &slot{src: core.NewSignal(cx, ""), rule: core.NewSignal(cx, Rule{}), run: core.NewSignal(cx, 0), mirrored: core.NewSignal(cx, false), ref: &core.Ref{}}
	}
	return p
}

// Pack is the pet's pack.
func (p *Pet) Pack() *Pack { return p.pack }

// Start sets up the pet's window, with Options.Window, puts it in the corner and has the pet greet the user.
func (p *Pet) Start() {
	if p.opts.Window {
		desktop.SetWindowLevel(p.cx, desktop.WindowLevelFloating)
		desktop.SetWindowWorkspaces(p.cx, desktop.WindowWorkspacesAll)
		desktop.SetWindowPointerEvents(p.cx, desktop.WindowPointerPainted)
		if p.opts.Place != nil {
			p.PlaceAt(*p.opts.Place)
		} else {
			p.PlaceAtCorner()
		}
		p.followScreens()
		p.watchPointer()
	}
	if p.opts.State != nil {
		first := true
		p.cx.Effect(func() {
			id := p.opts.State()
			changed := id != p.state && !first
			p.state, first = id, false
			if changed {
				p.cx.Untrack(p.stateChanged)
			}
		})
	}
	p.play(p.policy.Find(p.pack.Clips.Greeting), phaseStartup, false)
}

// View is the pet: two players under a body that takes the pointer.
func (p *Pet) View() core.Node {
	b := p.pack.Body
	var role core.Role
	if p.opts.Label != nil {
		role = core.RoleButton
	}
	st := core.Style{FlexGrow: 1}
	if !p.opts.Window {
		st = core.Style{Width: core.Pt(p.pack.Width), Height: core.Pt(p.pack.Height), FlexShrink: core.NoShrink}
	}
	players := []core.Node{p.slots[0].view(p, 0), p.slots[1].view(p, 1)}
	body := core.View{
		TestID:    "body",
		Role:      role,
		LabelFunc: p.opts.Label,
		OnPress:   func(core.PressEvent) { p.click() },
		OnContextMenu: func(e core.ContextMenuEvent) {
			if p.opts.Menu != nil {
				desktop.PopupMenu(p.cx, p.opts.Menu(), e.Position, nil)
			}
		},
		OnPan: p.pan,
	}
	if p.pack.painted() {
		body.PointerEvents, body.Style, body.Children = core.PointerEventsBoxNone, fill(), players
		return core.View{PointerEvents: core.PointerEventsBoxNone, Style: st, Children: []core.Node{body}}
	}
	body.Style = core.Style{Position: core.Absolute, Left: core.Pct(b.Left), Top: core.Pct(b.Top), Width: core.Pct(b.Width), Height: core.Pct(b.Height)}
	return core.View{Style: st, Children: []core.Node{
		// The players take no pointer: a video counts as drawn over its whole box, where the pet fills only part of it.
		core.View{PointerEvents: core.PointerEventsNone, Style: fill(), Children: players},
		// The pet's body takes the presses, the drags and the right clicks; the rest of the window lets the pointer through. Pointer hit testing by the clip's alpha is NSGo's #599.
		body,
	}}
}

// fill is a style that covers the parent.
func fill() core.Style {
	return core.Style{Position: core.Absolute, Top: core.Pt(0), Right: core.Pt(0), Bottom: core.Pt(0), Left: core.Pt(0)}
}

// clipSource is where this platform's clips are: a sprite sheet, one image for every platform, or a video: HEVC with alpha on macOS, whose player opens no WebM, VP9 with alpha in WebM elsewhere, which Windows decodes itself (clipPlayer).
func clipSource(cx *core.Scope, pack *Pack, r Rule) string {
	if r.sheet() {
		return pack.Base + "/sheets/" + r.File
	}
	if cx.Env().OS() == core.OSMacOS {
		return pack.Base + "/mov/" + strings.TrimSuffix(r.File, ".webm") + ".mov"
	}
	if strings.HasSuffix(r.File, ".webm") {
		return pack.Base + "/webm/" + r.File
	}
	return pack.Base + "/webm/" + r.File + ".webm"
}

// ClipView plays one of a pack's clips over and over, muted and contained in its box, as a host's list of pets previews each: in a core.Video, or on Windows in the engine's own decoder, as the pet plays its clips there. A clip the pack lacks shows nothing.
type ClipView struct {
	Pack *Pack
	// Clip is the clip's ID, as Play takes, such as Pack.Clips.Idle.
	Clip   string
	Class  string
	Style  core.Style
	TestID string
}

// Render implements core.Node.
func (v ClipView) Render(cx *core.Scope) core.Node {
	r := v.Pack.Policy.Find(v.Clip)
	if r.ID == "" {
		return core.View{Class: v.Class, Style: v.Style, TestID: v.TestID}
	}
	src := clipSource(cx, v.Pack, r)
	if r.sheet() {
		run := core.NewSignal(cx, 0)
		return core.View{Class: v.Class, Style: v.Style, Children: []core.Node{sheetView{
			clip:       func() (Rule, string) { return r, src },
			pack:       v.Pack,
			run:        run.Get,
			paused:     func() bool { return false },
			onLoad:     func() {},
			onProgress: func(time.Duration) {},
			onEnd:      func() { run.Set(run.GetUntracked() + 1) },
			testID:     v.TestID,
		}}}
	}
	if cx.Env().OS() != core.OSWindows {
		return core.Video{Source: src, Repeat: true, Muted: true, ResizeMode: core.Contain, Class: v.Class, Style: v.Style, Label: v.Pack.Name, TestID: v.TestID}
	}
	// The decoder stops with the view, as clipView's cleanup stops its player; at the end the player reads the clip again and keeps its last frame up until the first shows.
	var pl *clipPlayer
	return clipView{
		src:        func() string { return src },
		paused:     func() bool { return false },
		style:      func() core.Style { return v.Style },
		onLoad:     func() {},
		onProgress: func(time.Duration) {},
		onEnd:      func() { pl.restart() },
		onError:    func(err error) { log.Printf("clip %s: %v", src, err) },
		player:     &pl,
		class:      v.Class,
		label:      v.Pack.Name,
		testID:     v.TestID,
	}
}

// slot is one of two players: the next clip loads in the hidden one and shows once it has a picture, so the pet never blinks out between clips.
type slot struct {
	src *core.Signal[string]
	// rule is the clip src is of, and run counts how often a sheet started again.
	rule     *core.Signal[Rule]
	run      *core.Signal[int]
	mirrored *core.Signal[bool]
	ref      *core.Ref
	// player plays the clips on Windows instead of a video, nil elsewhere.
	player *clipPlayer
}

func (s *slot) view(p *Pet, i int) core.Node {
	paused := func() bool { return p.front.Get() != i && p.pending.Get() != i }
	style := func() core.Style {
		st := fill()
		st.Opacity = core.Alpha(0)
		if p.front.Get() == i {
			st.Opacity = core.Alpha(1)
		} else if p.pack.painted() {
			// Unseen it would still take the pointer.
			st.Left, st.Right = core.Pt(-2*p.pack.Width), core.Pt(2*p.pack.Width)
		}
		if s.mirrored.Get() {
			st.Transform = core.Transform{ScaleX: -1}
		}
		return st
	}
	loaded := func() {
		if p.pending.GetUntracked() == i {
			p.front.Set(i)
			p.pending.Set(-1)
		}
	}
	progress := func(position time.Duration) {
		if p.front.GetUntracked() == i {
			p.progress(position)
		}
	}
	ended := func() {
		if p.front.GetUntracked() == i && p.pending.GetUntracked() < 0 {
			p.finished()
		}
	}
	// A pack mounts only the players its clips need, so one of sheets opens no video.
	if !p.policy.hasSheets() {
		return s.video(p, i, s.src.Get, paused, style, loaded, progress, ended)
	}
	players := []core.Node{sheetView{
		clip: func() (Rule, string) {
			if r := s.rule.Get(); r.sheet() {
				return r, s.src.Get()
			}
			return Rule{}, ""
		},
		run: s.run.Get, paused: paused, onLoad: loaded, onProgress: progress, onEnd: ended, pack: p.pack, testID: sheetIDs[i],
	}}
	if p.policy.hasVideos() {
		source := func() string {
			if s.rule.Get().sheet() {
				return ""
			}
			return s.src.Get()
		}
		players = append(players, s.video(p, i, source, paused, fill, loaded, progress, ended))
	}
	return core.View{PointerEvents: core.PointerEventsBoxNone, StyleFunc: style, Children: players}
}

// video is the slot's player of the clips that are videos.
func (s *slot) video(p *Pet, i int, source func() string, paused func() bool, style func() core.Style, loaded func(), progress func(time.Duration), ended func()) core.Node {
	failed := func(err error) { log.Printf("clip %s: %v", s.src.GetUntracked(), err) }
	if p.cx.Env().OS() == core.OSWindows {
		return clipView{src: source, paused: paused, style: style, onLoad: loaded, onProgress: progress, onEnd: ended, onError: failed, player: &s.player, label: p.pack.Name, testID: slotIDs[i]}
	}
	return core.Video{
		SourceFunc:       source,
		PausedFunc:       paused,
		Muted:            true,
		ResizeMode:       core.Contain,
		Ref:              s.ref,
		StyleFunc:        style,
		OnLoad:           func(core.VideoInfo) { loaded() },
		OnProgress:       func(position, _ time.Duration) { progress(position) },
		ProgressInterval: 33 * time.Millisecond,
		OnEnd:            ended,
		OnError:          failed,
		Label:            p.pack.Name,
		TestID:           slotIDs[i],
	}
}

// rewind plays the slot's clip again from the start and says whether the slot may show at once. A video seeks in the player it has open; Windows' player reads and decodes the clip again, and until its first frame is up shows the frame it last showed, so the slot waits for the load as for a new clip.
func (s *slot) rewind() (now bool) {
	if s.rule.GetUntracked().sheet() {
		s.run.Set(s.run.GetUntracked() + 1)
		return true
	}
	if s.player != nil {
		s.player.restart()
		return false
	}
	s.ref.Seek(0)
	return true
}

// slotIDs name the two players for tests.
var slotIDs = [2]string{"slot0", "slot1"}

// sheetIDs name the two players' sprite sheets for tests.
var sheetIDs = [2]string{"sheet0", "sheet1"}

// Phases of what the pet is doing, as Big Blue Fish names them.
const (
	phaseStartup      = "Startup"
	phaseIdle         = "Idle"
	phaseEvent        = "Event"
	phaseClick        = "Click"
	phaseDrag         = "Drag"
	phaseDaily        = "Daily"
	phaseOutbound     = "Outbound"
	phaseBetweenMoves = "BetweenMoves"
	phaseReturn       = "Return"
	phaseExit         = "Exit"
)

func (p *Pet) contextAt(now time.Time) Context {
	var c Context
	if p.opts.Context != nil {
		c = p.opts.Context()
	} else if desktop.CanReadFrontmostApp(p.cx) {
		c.Coding = isCodingApp(desktop.FrontmostApp(p.cx).ID)
	}
	if c.Now.IsZero() {
		if now.IsZero() {
			now = time.Now()
		}
		c.Now = now
	}
	return c
}

func (p *Pet) context() Context { return p.contextAt(time.Time{}) }

// isCodingApp reports whether id is an editor or terminal bundle ID, prefix, or executable path.
func isCodingApp(id string) bool {
	if id == "" {
		return false
	}
	if strings.HasPrefix(id, "com.jetbrains.") || strings.HasPrefix(id, "dev.warp.") {
		return true
	}
	base := id
	for i := len(id) - 1; i >= 0; i-- {
		if id[i] == '/' || id[i] == '\\' {
			base = id[i+1:]
			break
		}
	}
	switch base {
	case "com.microsoft.VSCode", "com.apple.dt.Xcode", "com.jetbrains.", "dev.zed.Zed", "com.todesktop.230313mzl4w4u92",
		"com.apple.Terminal", "com.googlecode.iterm2", "dev.warp.", "com.mitchellh.ghostty", "net.kovidgoyal.kitty",
		"code", "Code.exe", "idea", "WindowsTerminal.exe", "org.gnome.Terminal":
		return true
	}
	return false
}

// clipSourceFor resolves and caches the platform clip source for r.
func (p *Pet) clipSourceFor(r Rule) string {
	os := p.cx.Env().OS()
	if p.clipSources != nil && p.sourceOS == os {
		if src, ok := p.clipSources[r.ID]; ok {
			return src
		}
	} else {
		p.sourceOS = os
		p.clipSources = make(map[string]string, min(len(p.policy.Rules), 16))
	}
	src := clipSourceForOS(os, p.pack, r)
	p.clipSources[r.ID] = src
	return src
}

// clipSourceForOS is clipSource with the OS already read.
func clipSourceForOS(os core.OS, pack *Pack, r Rule) string {
	if r.sheet() {
		return pack.Base + "/sheets/" + r.File
	}
	if os == core.OSMacOS {
		return pack.Base + "/mov/" + strings.TrimSuffix(r.File, ".webm") + ".mov"
	}
	if strings.HasSuffix(r.File, ".webm") {
		return pack.Base + "/webm/" + r.File
	}
	return pack.Base + "/webm/" + r.File + ".webm"
}

// play shows rule's clip, mirrored when asked, for phase.
func (p *Pet) play(r Rule, phase string, mirrored bool) {
	log.Printf("play %s (%s)", r.ID, phase)
	p.phase = phase
	src := p.clipSourceFor(r)
	front := p.front.GetUntracked()
	back := 1 - front
	s := p.slots[back]
	s.mirrored.Set(mirrored)
	// Two clips may share an image and differ in how they play it.
	s.rule.Set(r)
	if s.src.GetUntracked() == src {
		// The hidden player has this clip already: play it again from the start and show it.
		if s.rewind() {
			p.pending.Set(-1)
			p.front.Set(back)
		} else {
			p.pending.Set(back)
		}
		return
	}
	s.src.Set(src)
	p.pending.Set(back)
}

func (p *Pet) choose(pool string) (Rule, bool) { return p.policy.Choose(pool, p.context(), p.rnd) }

func (p *Pet) chooseAt(pool string, now time.Time) (Rule, bool) {
	return p.policy.Choose(pool, p.contextAt(now), p.rnd)
}

// playIdle plays what the pet does between events: the clip of the host's state, or an idle without one.
func (p *Pet) playIdle() {
	p.playIdleAt(time.Time{})
}

func (p *Pet) playIdleAt(now time.Time) {
	if p.state != "" {
		if r := p.policy.Find(p.state); r.ID != "" {
			p.play(r, phaseIdle, false)
			return
		}
	}
	if r, ok := p.chooseAt("Idle", now); ok {
		p.play(r, phaseIdle, false)
	}
}

// stateChanged shows the host's new state at once, except on a pet that is leaving or that the user holds, which shows it as it is let go.
func (p *Pet) stateChanged() {
	if p.phase == phaseExit || p.dragging {
		return
	}
	if p.phase == phaseStartup {
		p.nextEvent = time.Now().Add(p.eventInterval())
	}
	p.move = nil
	p.playIdle()
}

// eventInterval is the time between events, 40 seconds unless the pet says otherwise.
func (p *Pet) eventInterval() time.Duration {
	if s := p.pack.EventSeconds; s > 0 {
		return time.Duration(s) * time.Second
	}
	return 40 * time.Second
}

// finished runs as the front clip ends, and picks what follows, as Big Blue Fish's AnimationFinished.
func (p *Pet) finished() {
	if r := p.slots[p.front.GetUntracked()].rule.GetUntracked(); r.Once && p.phase == phaseIdle && r.ID == p.state {
		return
	}
	switch p.phase {
	case phaseExit:
		p.left()
		return
	case phaseDrag:
		// Hold the last pose until the pet is let go; a sheet, which ends on its first frame, dangles on.
		if s := p.slots[p.front.GetUntracked()]; s.rule.GetUntracked().sheet() {
			s.rewind()
		}
		return
	case phaseOutbound:
		if m := p.move; m != nil {
			p.moveTo(m.end, m.origin.Y)
			p.play(p.mustChoose("Idle"), phaseBetweenMoves, false)
			return
		}
	case phaseBetweenMoves:
		if m := p.move; m != nil {
			m.start, m.end, m.hasLastX = m.end, m.origin.X, false
			p.play(m.rule, phaseReturn, !m.mirrored)
			return
		}
	case phaseReturn:
		if m := p.move; m != nil {
			p.moveTo(m.origin.X, m.origin.Y)
			p.move = nil
		}
	case phaseStartup:
		p.nextEvent = time.Now().Add(p.eventInterval())
	}
	p.boundary()
}

func (p *Pet) mustChoose(pool string) Rule {
	r, ok := p.choose(pool)
	if !ok {
		return p.policy.Find(p.pack.Clips.Idle)
	}
	return r
}

// boundary picks the next clip between clips, as Big Blue Fish's AnimationBoundary.
func (p *Pet) boundary() {
	if p.dragging {
		p.playIdle()
		return
	}
	if p.state != "" {
		if r := p.policy.Find(p.state); r.ID != "" {
			p.play(r, phaseIdle, false)
			return
		}
	}
	now := time.Now()
	if c := p.pack.Clips; c.Daily != "" && now.Hour() == c.DailyHour {
		y, m, d := now.Date()
		day := int32(y*10000 + int(m)*100 + d)
		if p.lastDailyDay != day {
			p.lastDailyDay = day
			p.play(p.policy.Find(c.Daily), phaseDaily, false)
			return
		}
	}
	if !now.Before(p.nextEvent) {
		p.nextEvent = now.Add(p.eventInterval())
		if r, ok := p.chooseAt("Event", now); ok {
			p.startEvent(r)
			return
		}
	}
	p.playIdleAt(now)
}

// startEvent plays an event, walking the window for one with a MoveKind.
func (p *Pet) startEvent(r Rule) {
	// Where motion is reduced a sheet stands still, so the window does too.
	still := r.sheet() && core.Untracked(p.cx, p.cx.Env().ReduceMotion)
	if r.MoveKind == "" || !p.opts.Window || still {
		p.play(r, phaseEvent, false)
		return
	}
	f := desktop.Frame(p.cx)
	lead, tail, length := 2.0, 2.0, 10.0
	if r.MoveKind == "Run" {
		lead, tail = 1.75, 4.8
	}
	if r.sheet() {
		// A sheet's frames walk all the way.
		lead, tail, length = 0, 0, r.motion().Seconds()
	}
	m := &movement{
		rule:    r,
		origin:  core.Point{X: f.X, Y: f.Y},
		start:   f.X,
		lead:    lead,
		invSpan: 1.0 / (length - lead - tail),
	}
	// Seventy points to the left, or to the right where the screen ends.
	m.end = p.clampX(f.X - 70)
	if d := m.end - m.start; d > -15 && d < 15 {
		m.end = p.clampX(f.X + 70)
	}
	m.mirrored = m.end > m.start
	p.move = m
	p.play(r, phaseOutbound, m.mirrored)
}

// progress moves the window along while a walking clip plays, as Big Blue Fish's MoveWithAnimation: the walk takes the clip's middle, between a lead and a tail.
func (p *Pet) progress(position time.Duration) {
	m := p.move
	if m == nil || p.phase != phaseOutbound && p.phase != phaseReturn {
		return
	}
	fraction := min(max((position.Seconds()-m.lead)*m.invSpan, 0), 1)
	x := m.start + (m.end-m.start)*core.Points(fraction)
	if m.hasLastX && m.lastX == x {
		return
	}
	m.lastX, m.hasLastX = x, true
	p.moveTo(x, m.origin.Y)
}

func (p *Pet) moveTo(x, y core.Points) {
	p.setFrame(desktop.WindowFrame{X: x, Y: y, Move: true})
}

// screen is the visible frame of the display the window is on, the main display's when none holds its center.
func (p *Pet) screen() core.Bounds {
	f := desktop.Frame(p.cx)
	return p.screenAt(core.Point{X: f.X + f.Width/2, Y: f.Y + f.Height/2})
}

func (p *Pet) screenAt(center core.Point) core.Bounds {
	var main core.Bounds
	for _, d := range p.cx.Env().Displays() {
		if d.Frame.Contains(center) {
			return d.VisibleFrame
		}
		if d.Main {
			main = d.VisibleFrame
		}
	}
	return main
}

func (p *Pet) clampX(x core.Points) core.Points {
	s := p.screen()
	if s.Size.Width == 0 {
		return x
	}
	return min(max(x, s.Origin.X), s.Origin.X+s.Size.Width-p.pack.Width)
}

// PlaceAtCorner sizes the pet's window for the pet and puts it on the bottom right of the screen, above the Dock or the taskbar; without Options.Window it does nothing.
func (p *Pet) PlaceAtCorner() {
	if !p.opts.Window {
		return
	}
	p.home = nil
	s := p.screen()
	if s.Size.Width == 0 {
		return
	}
	p.setFrame(desktop.WindowFrame{
		X: s.Origin.X + s.Size.Width - p.pack.Width - 24, Y: s.Origin.Y + s.Size.Height - p.pack.Height,
		Move: true, Width: p.pack.Width, Height: p.pack.Height,
	})
}

// PlaceAt sizes the pet's window for the pet and puts its top left corner at at, or as near as the whole pet shows on the screen; without Options.Window it does nothing.
func (p *Pet) PlaceAt(at core.Point) {
	if !p.opts.Window {
		return
	}
	p.homePos = at
	p.home = &p.homePos
	s := p.screenAt(core.Point{X: at.X + p.pack.Width/2, Y: at.Y + p.pack.Height/2})
	if s.Size.Width > 0 {
		at.X = max(s.Origin.X, min(at.X, s.Origin.X+s.Size.Width-p.pack.Width))
		at.Y = max(s.Origin.Y, min(at.Y, s.Origin.Y+s.Size.Height-p.pack.Height))
	}
	p.setFrame(desktop.WindowFrame{X: at.X, Y: at.Y, Move: true, Width: p.pack.Width, Height: p.pack.Height})
}

// followScreens puts the window back where it belongs as the screens change, such as when the one it stood on goes.
func (p *Pet) followScreens() {
	first := true
	p.cx.Effect(func() {
		p.cx.Env().Displays()
		if first || p.dragging {
			first = false
			return
		}
		p.cx.Untrack(func() {
			p.move = nil
			if p.home != nil {
				p.PlaceAt(*p.home)
			} else {
				p.PlaceAtCorner()
			}
		})
	})
}

func (p *Pet) click() {
	if p.opts.OnPress != nil && p.phase != phaseExit {
		p.opts.OnPress()
	}
	if p.phase == phaseExit || p.phase == phaseStartup {
		return
	}
	p.move = nil
	if r, ok := p.choose("Click"); ok {
		p.play(r, phaseClick, false)
	}
}

// setFrame sends the window to f.
func (p *Pet) setFrame(f desktop.WindowFrame) {
	p.at = core.Point{X: f.X, Y: f.Y}
	desktop.SetWindowFrame(p.cx, f)
}

// pan drags the pet: the window goes as far as the pointer did on the screen since the press. Its own frame does not say how far that is, as the platform reports it only after the window moved. A pet in the host's view dangles where it is.
func (p *Pet) pan(e core.PanEvent) {
	if p.phase == phaseExit {
		return
	}
	switch e.Phase {
	case core.GestureBegan:
		p.dragging, p.dropped = true, nil
		p.from = p.at
		if f := desktop.Frame(p.cx); f.Move {
			p.from = core.Point{X: f.X, Y: f.Y}
		}
		// The pan begins some points after the press, which the window catches up on.
		p.grab = core.Point{X: e.ScreenPosition.X - e.Translation.X, Y: e.ScreenPosition.Y - e.Translation.Y}
		p.move = nil
		p.play(p.policy.Find(p.pack.Clips.Drag), phaseDrag, false)
	case core.GestureChanged:
		p.dragTo(e)
	case core.GestureEnded, core.GestureCancelled:
		// A flick may end without a step between.
		if e.Phase == core.GestureEnded && e.Translation != (core.Point{}) {
			p.dragTo(e)
		}
		p.dragging = false
		p.playIdle()
		if p.dropped != nil {
			p.homePos = *p.dropped
			p.home = &p.homePos
			if p.opts.OnPlace != nil {
				p.opts.OnPlace(p.homePos)
			}
		}
	}
}

// dragTo takes the pet's window to where the pointer is by now.
func (p *Pet) dragTo(e core.PanEvent) {
	if !p.opts.Window {
		return
	}
	p.droppedPos = core.Point{X: p.from.X + e.ScreenPosition.X - p.grab.X, Y: p.from.Y + e.ScreenPosition.Y - p.grab.Y}
	p.dropped = &p.droppedPos
	p.setFrame(desktop.WindowFrame{X: p.droppedPos.X, Y: p.droppedPos.Y, Move: true})
}

// Act plays an event now, and the next one an event interval later.
func (p *Pet) Act() {
	if p.phase == phaseExit {
		return
	}
	if r, ok := p.choose("Event"); ok {
		p.nextEvent = time.Now().Add(p.eventInterval())
		p.startEvent(r)
	}
}

// Play plays the clip id names, which a host maps its own states to, such as a session running, waiting or done; the pet goes on by its rules once the clip ends. It reports false, playing nothing, for a clip the pack lacks or a pet leaving.
func (p *Pet) Play(id string) bool {
	r := p.policy.Find(id)
	if r.ID == "" || p.phase == phaseExit {
		return false
	}
	p.move = nil
	p.play(r, phaseEvent, false)
	return true
}

// Leave plays the pet's exit clip and runs done as it ends, or eight seconds later should it never end; done runs once, and a second Leave does nothing. The host closes the pet's window or view in done.
func (p *Pet) Leave(done func()) {
	if p.phase == phaseExit {
		return
	}
	if done == nil {
		done = func() {}
	}
	p.left = sync.OnceFunc(done)
	p.move = nil
	p.play(p.policy.Find(p.pack.Clips.Exit), phaseExit, false)
	// Leave even if the clip never ends.
	p.cx.AfterFunc(8*time.Second, p.left)
}
