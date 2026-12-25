package pet

import (
	"bytes"
	"io/fs"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

func dot(t *testing.T) *Pack {
	t.Helper()
	packs, err := Load(os.DirFS("testdata/sheets"), "asset:pets")
	if err != nil {
		t.Fatal(err)
	}
	return packs[0]
}

var strip = core.Size{Width: 2880, Height: 240}

func sheetSource(app *nsgotest.App, id string) string {
	return strings.TrimSuffix(strings.TrimPrefix(app.FindMounted("id:"+id).Image.Source.URI, "asset:pets/dot/sheets/"), ".png")
}

// frameOf is the frame the sheet in player id shows, from how far it moved left in its box.
func frameOf(app *nsgotest.App, id string) int {
	return int(-app.FindMounted("id:"+id).Frame.Origin.X/120 + .5)
}

// idling starts dot and lets it greet, so that its idle plays in sheet0.
func idling(t *testing.T, opts Options, env ...nsgotest.Option) (*nsgotest.App, *Pet) {
	t.Helper()
	var p *Pet
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		p = New(cx, dot(t), opts)
		cx.Post(p.Start)
		return p.View()
	}, append([]nsgotest.Option{linux}, env...)...)
	app.Load("id:sheet1", strip)
	app.Advance(1100 * time.Millisecond)
	if got := sheetSource(app, "sheet0"); got != "idle" {
		t.Fatalf("after the greeting's two hops = %q, want the idle", got)
	}
	app.Load("id:sheet0", strip)
	return app, p
}

// A pack of sheets plays frame by frame, rests on the first one, and opens no video.
func TestSheetPlaysAndRests(t *testing.T) {
	app, _ := idling(t, Options{})
	if n := len(app.Query("id:slot0")) + len(app.Query("id:slot1")); n != 0 {
		t.Fatalf("a pack of sheets mounted %d videos", n)
	}
	if f := frameOf(app, "sheet0"); f != 0 {
		t.Fatalf("starts on frame %d", f)
	}
	app.Advance(350 * time.Millisecond)
	if f := frameOf(app, "sheet0"); f != 3 {
		t.Fatalf("after three paces frame %d, want 3", f)
	}
	app.Advance(990*time.Millisecond + 2*time.Second)
	if f := frameOf(app, "sheet0"); f != 0 {
		t.Fatalf("rests on frame %d, want the first", f)
	}
	if got := sheetSource(app, "sheet1"); got != "hop" {
		t.Fatalf("the next clip came before the rest was over: %q", got)
	}
	app.Advance(time.Second)
	if got := sheetSource(app, "sheet1"); got != "idle" {
		t.Fatalf("after the rest = %q, want the next idle", got)
	}
}

// Where motion is reduced a sheet holds one frame and the pet still goes on by its rules.
func TestSheetHoldsStillForLessMotion(t *testing.T) {
	still := nsgotest.Environment(core.Environment{OS: core.OSLinux, Idiom: core.IdiomDesktop, ReduceMotion: true})
	app, _ := idling(t, Options{}, still)
	app.Advance(550 * time.Millisecond)
	if f := frameOf(app, "sheet0"); f != 0 {
		t.Fatalf("moved to frame %d", f)
	}
	app.Advance(4 * time.Second)
	if got := sheetSource(app, "sheet1"); got != "idle" {
		t.Fatalf("after the clip's time = %q, want the next idle", got)
	}
}

// A clip that shares its image with the one before in its player plays by its own rule.
func TestClipsMayShareASheet(t *testing.T) {
	app, p := idling(t, Options{})
	app.Press("id:body")
	app.Advance(600 * time.Millisecond)
	if p.phase != phaseIdle {
		t.Fatalf("after the click's one hop the pet is at %s, so it hopped twice as the greeting does", p.phase)
	}
}

// The host's state shows at once, holds in place of idles and events, comes back after a click and ends with the state.
func TestStateHoldsItsClip(t *testing.T) {
	var state *core.Signal[string]
	var p *Pet
	pressed := 0
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		state = core.NewSignal(cx, "")
		p = New(cx, dot(t), Options{State: state.Get, OnPress: func() { pressed++ }})
		cx.Post(p.Start)
		return p.View()
	}, linux)
	app.Load("id:sheet1", strip)
	app.Advance(1100 * time.Millisecond)
	app.Load("id:sheet0", strip)
	app.Post(func() { state.Set("busy") })
	app.Settle()
	if got := sheetSource(app, "sheet1"); got != "busy" {
		t.Fatalf("on the state = %q, want busy at once", got)
	}
	app.Load("id:sheet1", strip)
	app.Press("id:body")
	if got := sheetSource(app, "sheet0"); got != "hop" || pressed != 1 {
		t.Fatalf("a click shows %q and told the host %d times", got, pressed)
	}
	app.Load("id:sheet0", strip)
	app.Advance(time.Second)
	if p.phase != phaseIdle || p.slots[p.front.GetUntracked()].rule.GetUntracked().ID != "busy" {
		t.Fatalf("after the click %s of %s, want busy again", p.phase, p.slots[p.front.GetUntracked()].rule.GetUntracked().ID)
	}
	app.Post(func() { state.Set("nothing the pack has") })
	app.Settle()
	next := p.slots[p.front.GetUntracked()]
	if i := p.pending.GetUntracked(); i >= 0 {
		next = p.slots[i]
	}
	if got := next.rule.GetUntracked().ID; got != "idle" {
		t.Fatalf("without the state = %q, want an idle", got)
	}
}

// A sheet that cannot play is refused with its pack.
func TestSheetRefusesWhatCannotPlay(t *testing.T) {
	for _, bad := range []string{`"Frames": 4`, `"Frames": -1, "FrameMs": 100`, `"Frames": 4, "FrameMs": 100, "Still": 4`, `"Frames": 4, "FrameMs": 100, "RestMs": -1`} {
		if _, err := NewPolicy([]byte(`[{ "Id": "a", "File": "a.png", ` + bad + ` }]`)); err == nil {
			t.Errorf("%s passed", bad)
		}
	}
}

// A preview plays its sheet over and over.
func TestClipViewRepeatsASheet(t *testing.T) {
	pack := dot(t)
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		return core.View{Children: []core.Node{ClipView{Pack: pack, Clip: "click", TestID: "clip", Style: core.Style{Width: core.Pt(120), Height: core.Pt(120)}}}}
	}, linux)
	app.Load("id:clip", strip)
	app.Advance(170 * time.Millisecond)
	if f := frameOf(app, "clip"); f != 3 {
		t.Fatalf("frame %d after three paces", f)
	}
	app.Advance(520 * time.Millisecond)
	if f := frameOf(app, "clip"); f != 3 {
		t.Fatalf("frame %d a round later, want 3 again", f)
	}
}

// A sheet keeps the pack's shape in a box of another, as a video does.
func TestSheetIsContained(t *testing.T) {
	pack := dot(t)
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		return core.View{Children: []core.Node{ClipView{Pack: pack, Clip: "click", TestID: "clip", Style: core.Style{Width: core.Pt(200), Height: core.Pt(60)}}}}
	}, linux)
	if f := app.FindMounted("id:clip").Frame; f.Size != (core.Size{Width: 600, Height: 60}) {
		t.Fatalf("ten square frames take %v in a box 60 high, want 600 by 60", f.Size)
	}
}

// A clip cut short leaves no timer behind that would hurry it the next time.
func TestSheetStartsAfreshAfterACut(t *testing.T) {
	app, _ := idling(t, Options{})
	app.Advance(500 * time.Millisecond)
	app.Press("id:body")
	app.Advance(520 * time.Millisecond)
	if got := sheetSource(app, "sheet0"); got != "idle" {
		t.Fatalf("after the click = %q", got)
	}
	was := frameOf(app, "sheet0")
	app.Advance(330 * time.Millisecond)
	if f := frameOf(app, "sheet0"); f != was+3 {
		t.Fatalf("three paces moved from frame %d to %d", was, f)
	}
}

// The pet dangles on for as long as the user holds it, and the host hears where it was let go.
func TestDragDanglesOnAndTellsThePlace(t *testing.T) {
	var placed []core.Point
	app, p := idling(t, Options{Window: true, OnPlace: func(at core.Point) { placed = append(placed, at) }})
	pan := func(phase core.GesturePhase, x, y core.Points) {
		app.Post(func() { p.pan(core.PanEvent{Phase: phase, Translation: core.Point{X: x, Y: y}}) })
		app.Settle()
	}
	pan(core.GestureBegan, 0, 0)
	app.Load("id:sheet1", strip)
	pan(core.GestureChanged, 5, 7)
	app.Advance(3 * time.Second)
	if p.phase != phaseDrag {
		t.Fatalf("held, the pet is at %s", p.phase)
	}
	before := frameOf(app, "sheet1")
	app.Advance(200 * time.Millisecond)
	if f := frameOf(app, "sheet1"); f == before {
		t.Fatalf("held for three seconds, the pet froze on frame %d", f)
	}
	want := *p.dropped
	pan(core.GestureEnded, 5, 7)
	if len(placed) != 1 || placed[0] != want {
		t.Fatalf("let go at %v, the host heard %v", want, placed)
	}
	pan(core.GestureBegan, 0, 0)
	pan(core.GestureEnded, 0, 0)
	if len(placed) != 1 {
		t.Fatalf("a hold that moved nothing told the host %v", placed)
	}
}

// A pack may mix videos and sheets: a sheet that comes back after a video waits for its image again.
func TestMixedPackWaitsForItsImage(t *testing.T) {
	pack := dot(t)
	rules := append([]Rule(nil), pack.Policy.Rules...)
	rules = append(rules, Rule{ID: "film", File: "film.webm", Pool: "Disabled"})
	policy := &Policy{Rules: rules, byID: map[string]Rule{}}
	for _, r := range rules {
		policy.byID[r.ID] = r
	}
	mixed := *pack
	mixed.Policy = policy
	var p *Pet
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		p = New(cx, &mixed, Options{})
		cx.Post(p.Start)
		return p.View()
	}, linux)
	play := func(id string) { app.Post(func() { p.Play(id) }); app.Settle() }
	app.Load("id:sheet1", strip)
	play("film")
	app.Play("id:slot0", core.VideoInfo{Duration: time.Second})
	play("film")
	app.Play("id:slot1", core.VideoInfo{Duration: time.Second})
	play("dangle")
	app.Load("id:sheet0", strip)
	play("hop")
	app.Advance(300 * time.Millisecond)
	if f := frameOf(app, "sheet1"); f != 0 {
		t.Fatalf("on frame %d before its image was up", f)
	}
	app.Load("id:sheet1", strip)
	app.Advance(170 * time.Millisecond)
	if f := frameOf(app, "sheet1"); f != 3 {
		t.Fatalf("on frame %d after three paces, want 3", f)
	}
}

// Without a base the sheets come from the files themselves, which must hold every clip as one.
func TestLoadFromFilesAlone(t *testing.T) {
	files := func(change func(rules string) string) fstest.MapFS {
		out := fstest.MapFS{}
		for _, name := range []string{"pet.json", "animations.json"} {
			data, err := os.ReadFile("testdata/sheets/dot/" + name)
			if err != nil {
				t.Fatal(err)
			}
			if name == "animations.json" {
				data = []byte(change(string(data)))
			}
			out["dot/"+name] = &fstest.MapFile{Data: data}
		}
		for _, name := range []string{"idle", "hop", "dangle", "busy"} {
			out["dot/sheets/"+name+".png"] = &fstest.MapFile{Data: []byte(name)}
		}
		return out
	}
	packs, err := Load(files(func(s string) string { return s }), "")
	if err != nil {
		t.Fatal(err)
	}
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		p := New(cx, packs[0], Options{})
		cx.Post(p.Start)
		return p.View()
	}, linux)
	if got := app.FindMounted("id:sheet1").Image.Source; got.URI != "" || string(got.Data) != "hop" {
		t.Fatalf("the greeting plays from %q and %q, want the file's data", got.URI, got.Data)
	}
	for want, change := range map[string]func(string) string{
		"is a video": func(s string) string { return strings.Replace(s, `"Frames": 8, `, "", 1) },
		"gone.png":   func(s string) string { return strings.Replace(s, "dangle.png", "gone.png", 1) },
	} {
		if packs, err := Load(files(change), ""); len(packs) != 0 || err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("loaded %d pets with %v, want an error with %q", len(packs), err, want)
		}
	}
}

// A state's clip with Once plays a single time and holds its first frame until the state changes.
func TestStateClipPlaysOnce(t *testing.T) {
	pack := dot(t)
	for i := range pack.Policy.Rules {
		if pack.Policy.Rules[i].ID == "busy" {
			pack.Policy.Rules[i].Once = true
			pack.Policy.byID["busy"] = pack.Policy.Rules[i]
		}
	}
	var state *core.Signal[string]
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		state = core.NewSignal(cx, "busy")
		p := New(cx, pack, Options{State: state.Get})
		cx.Post(p.Start)
		return p.View()
	}, linux)
	app.Load("id:sheet1", strip)
	app.Advance(1100 * time.Millisecond)
	app.Load("id:sheet0", strip)
	app.Advance(330 * time.Millisecond)
	if got, f := sheetSource(app, "sheet0"), frameOf(app, "sheet0"); got != "busy" || f == 0 {
		t.Fatalf("the state shows frame %d of %q", f, got)
	}
	app.Advance(1500 * time.Millisecond)
	for range 20 {
		app.Advance(110 * time.Millisecond)
		if f := frameOf(app, "sheet0"); f != 0 {
			t.Fatalf("played out, the clip goes on to frame %d", f)
		}
	}
	app.Post(func() { state.Set("") })
	app.Settle()
	if got := sheetSource(app, "sheet1"); got != "idle" {
		t.Fatalf("after the state = %q, want the idle", got)
	}
}

// A pet with a label is a button to assistive technology, by the name its signals give it now.
func TestLabel(t *testing.T) {
	var name *core.Signal[string]
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		name = core.NewSignal(cx, "Dot, idle")
		return New(cx, dot(t), Options{Label: name.Get}).View()
	}, linux)
	app.Post(func() { name.Set("Dot, working") })
	app.Settle()
	if p := app.Find("id:body").Props; p.Role != core.RoleButton || p.Label != "Dot, working" {
		t.Fatalf("the pet is a %v called %q", p.Role, p.Label)
	}
}

// The pet moves onto a screen that is left as its own goes, and returns with it.
func TestFollowsItsScreen(t *testing.T) {
	screen := func(x core.Points, main bool) core.DisplayInfo {
		b := core.Bounds{Origin: core.Point{X: x}, Size: core.Size{Width: 1000, Height: 800}}
		return core.DisplayInfo{Main: main, Frame: b, VisibleFrame: b}
	}
	env := core.Environment{OS: core.OSLinux, Displays: []core.DisplayInfo{screen(0, true), screen(1000, false)}}
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		p := New(cx, dot(t), Options{Window: true, Place: &core.Point{X: 1500, Y: 300}})
		cx.Post(p.Start)
		return p.View()
	}, nsgotest.Environment(env))
	at := func() core.Point {
		var p core.Point
		for _, w := range app.Window {
			if w.Action == nsgotest.WindowSetFrame {
				p = core.Point{X: w.Frame.X, Y: w.Frame.Y}
			}
		}
		return p
	}
	if got := at(); got != (core.Point{X: 1500, Y: 300}) {
		t.Fatalf("starts at %v", got)
	}
	both := env.Displays
	env.Displays = both[:1]
	app.SetEnvironment(env)
	app.Settle()
	if got := at(); got != (core.Point{X: 1000 - dot(t).Width, Y: 300}) {
		t.Fatalf("without its screen it is at %v", got)
	}
	env.Displays = both
	app.SetEnvironment(env)
	app.Settle()
	if got := at(); got != (core.Point{X: 1500, Y: 300}) {
		t.Fatalf("with its screen back it is at %v", got)
	}
}

// Without a body in its manifest a pet of sheets takes the pointer by the pixels of the sheet that shows, and the one that waits is out of the way.
func TestPaintedPetTakesThePointer(t *testing.T) {
	pack := dot(t)
	pack.Body.Width = 0
	pressed := 0
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		p := New(cx, pack, Options{OnPress: func() { pressed++ }})
		cx.Post(p.Start)
		return p.View()
	}, linux)
	app.Load("id:sheet1", strip)
	if a := app.FindMounted("id:sheet1").Image.HitTestAlpha; a <= 0 {
		t.Fatalf("the sheet takes the pointer from an opacity of %v", a)
	}
	app.Press("id:sheet1")
	if pressed != 1 {
		t.Fatalf("a press on the sheet reached the host %d times", pressed)
	}
	// Both sheets sit in a box as wide as the pet, which clips them.
	left := func(id string) core.Points { return app.FindMounted("id:" + id).Bounds().Origin.X }
	if shown, waiting := left("sheet1"), left("sheet0"); shown != 0 || waiting > -pack.Width {
		t.Fatalf("the sheet that shows starts at %v, the one that waits at %v", shown, waiting)
	}
}

// A drag takes the window as far as the pointer goes on the screen, however late the platform reports the window's own frame.
func TestDragFollowsThePointer(t *testing.T) {
	var placed []core.Point
	b := core.Bounds{Size: core.Size{Width: 1440, Height: 800}}
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		p := New(cx, dot(t), Options{Window: true, Place: &core.Point{X: 900, Y: 500}, OnPlace: func(at core.Point) { placed = append(placed, at) }})
		cx.Post(p.Start)
		return p.View()
	}, nsgotest.Environment(core.Environment{OS: core.OSLinux, Displays: []core.DisplayInfo{{Main: true, Frame: b, VisibleFrame: b}}}))
	app.Pan("id:body", core.Point{X: -100, Y: -50}, core.Point{X: -250, Y: -120}, core.Point{X: -400, Y: -200})
	if len(placed) != 1 || placed[0] != (core.Point{X: 500, Y: 300}) {
		t.Fatalf("dragged 400 to the left and 200 up from 900, 500 the pet went to %v", placed)
	}
	app.Pan("id:body", core.Point{X: 60, Y: 40})
	if len(placed) != 2 || placed[1] != (core.Point{X: 560, Y: 340}) {
		t.Fatalf("flicked 60 to the right and 40 down the pet went to %v", placed)
	}
}

type countingFS struct {
	fs.FS
	opens atomic.Int64
}

func (c *countingFS) Open(name string) (fs.File, error) {
	c.opens.Add(1)
	return c.FS.Open(name)
}

func TestPackImageCachesEmbeddedSheet(t *testing.T) {
	idleData := []byte("fake-idle-webp-bytes")
	hopData := []byte("fake-hop-webp-bytes")
	mfs := fstest.MapFS{
		"idle.webp": &fstest.MapFile{Data: idleData},
		"hop.webp":  &fstest.MapFile{Data: hopData},
	}
	cfs := &countingFS{FS: mfs}
	p := &Pack{art: cfs}

	first := p.image("/sheets/idle.webp")
	second := p.image("/sheets/idle.webp")
	if !bytes.Equal(first.Data, idleData) || !bytes.Equal(second.Data, idleData) {
		t.Fatalf("unexpected sheet data: %q / %q", first.Data, second.Data)
	}
	if &first.Data[0] != &second.Data[0] {
		t.Fatal("second image call returned a freshly copied slice instead of cached bytes")
	}
	if got := cfs.opens.Load(); got != 1 {
		t.Fatalf("opens = %d, want 1", got)
	}

	hop := p.image("/sheets/hop.webp")
	if !bytes.Equal(hop.Data, hopData) {
		t.Fatalf("hop data = %q, want %q", hop.Data, hopData)
	}
	if got := cfs.opens.Load(); got != 2 {
		t.Fatalf("opens after second sheet = %d, want 2", got)
	}

	// Missing sheet is not cached.
	missing := p.image("/sheets/missing.webp")
	if len(missing.Data) != 0 {
		t.Fatalf("missing sheet returned %d bytes", len(missing.Data))
	}
	mfs["missing.webp"] = &fstest.MapFile{Data: []byte("appeared")}
	found := p.image("/sheets/missing.webp")
	if string(found.Data) != "appeared" {
		t.Fatalf("missing sheet was cached on error: got %q", found.Data)
	}

	// Concurrent reads are race-free.
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				s := p.image("/sheets/idle.webp")
				if !bytes.Equal(s.Data, idleData) {
					t.Errorf("concurrent read mismatch")
				}
			}
		}()
	}
	wg.Wait()
}

func BenchmarkPackImageEmbedded(b *testing.B) {
	sheetBytes := make([]byte, 512*1024)
	for i := range sheetBytes {
		sheetBytes[i] = byte(i)
	}
	p := &Pack{
		art: fstest.MapFS{
			"idle.webp": &fstest.MapFile{Data: sheetBytes},
		},
	}
	// Prime once so the benchmark measures repeated clip transitions.
	_ = p.image("/sheets/idle.webp")
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		src := p.image("/sheets/idle.webp")
		if len(src.Data) != len(sheetBytes) {
			b.Fatalf("got %d bytes", len(src.Data))
		}
	}
}
