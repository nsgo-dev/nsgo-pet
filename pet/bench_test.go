package pet

import (
	"image"
	"io"
	"log"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

func makeBenchYUV(w, h int, bt709, fullRange bool) *yuvPlanes {
	cw, ch := (w+1)/2, (h+1)/2
	y := make([]byte, w*h)
	u := make([]byte, cw*ch)
	v := make([]byte, cw*ch)
	for i := range y {
		y[i] = byte(16 + (i*37)%220)
	}
	for i := range u {
		u[i] = byte(64 + (i*17)%128)
		v[i] = byte(64 + (i*29)%128)
	}
	return &yuvPlanes{
		width: w, height: h,
		y: y, u: u, v: v,
		yStride: w, uStride: cw, vStride: cw,
		bt709: bt709, fullRange: fullRange,
	}
}

func makeBenchAlpha(w, h int, mode string) *yuvPlanes {
	if mode == "opaque" {
		return nil
	}
	y := make([]byte, w*h)
	for row := range h {
		for col := range w {
			idx := row*w + col
			switch mode {
			case "sparse":
				// Roughly 70% transparent, 22% opaque center, 8% translucent halo (typical pet frame).
				dx := col - w/2
				dy := row - h/2
				d2 := dx*dx + dy*dy
				switch {
				case d2 < 100*100:
					y[idx] = 255
				case d2 < 120*120:
					y[idx] = byte(1 + (idx % 254))
				default:
					y[idx] = 0
				}
			case "translucent":
				y[idx] = 128
			case "solid":
				y[idx] = 255
			}
		}
	}
	return &yuvPlanes{width: w, height: h, y: y, yStride: w}
}

func BenchmarkToRGBA(b *testing.B) {
	const w, h = 640, 360
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	cases := []struct {
		name      string
		bt709     bool
		fullRange bool
		alphaMode string
	}{
		{"SparseAlpha", false, false, "sparse"},
		{"Opaque", false, false, "opaque"},
		{"SolidAlpha", false, false, "solid"},
		{"Translucent", true, true, "translucent"},
	}
	for _, tc := range cases {
		p := makeBenchYUV(w, h, tc.bt709, tc.fullRange)
		a := makeBenchAlpha(w, h, tc.alphaMode)
		b.Run(tc.name, func(b *testing.B) {
			b.SetBytes(int64(w * h * 4))
			b.ReportAllocs()
			for b.Loop() {
				p.toRGBA(dst, a)
			}
		})
	}
}

func BenchmarkDemuxClip(b *testing.B) {
	data, err := os.ReadFile(filepath.Join(appPets, "bigbluefish", "webm", "待机呼吸休闲.webm"))
	if err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	for b.Loop() {
		c, err := demuxClip(data)
		if err != nil {
			b.Fatal(err)
		}
		if len(c.frames) == 0 {
			b.Fatal("empty clip")
		}
	}
}

func BenchmarkPolicyChoose(b *testing.B) {
	data, err := os.ReadFile(filepath.Join(appPets, "bigbluefish", "animations.json"))
	if err != nil {
		b.Fatal(err)
	}
	pol, err := NewPolicy(data)
	if err != nil {
		b.Fatal(err)
	}
	ctx := Context{
		Now:     time.Date(2026, 12, 22, 12, 30, 0, 0, time.UTC),
		Coding:  true,
		Working: true,
	}
	for _, pool := range []string{"Event", "Idle", "Click"} {
		b.Run(pool, func(b *testing.B) {
			rnd := rand.New(rand.NewPCG(1, 2))
			b.ReportAllocs()
			for b.Loop() {
				if _, ok := pol.Choose(pool, ctx, rnd); !ok {
					b.Fatal("no rule chosen")
				}
			}
		})
	}
}

func BenchmarkPolicyWeight(b *testing.B) {
	data, err := os.ReadFile(filepath.Join(appPets, "bigbluefish", "animations.json"))
	if err != nil {
		b.Fatal(err)
	}
	pol, err := NewPolicy(data)
	if err != nil {
		b.Fatal(err)
	}
	var festRule Rule
	for _, r := range pol.Rules {
		if r.Festival == "Christmas" {
			festRule = r
			break
		}
	}
	ctx := Context{
		Now:    time.Date(2026, 12, 22, 12, 30, 0, 0, time.UTC),
		Coding: true,
	}
	b.ReportAllocs()
	var sink float64
	for b.Loop() {
		sink += pol.Weight(festRule, ctx)
	}
	_ = sink
}

func BenchmarkIsCodingApp(b *testing.B) {
	cases := []struct {
		name string
		id   string
	}{
		{"Miss", "com.apple.Safari"},
		{"PrefixHit", "com.jetbrains.goland"},
		{"PathHit", `C:\Program Files\Microsoft VS Code\Code.exe`},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			var sink bool
			for b.Loop() {
				sink = isCodingApp(tc.id)
			}
			_ = sink
		})
	}
}

func BenchmarkPackPainted(b *testing.B) {
	fishData, err := os.ReadFile(filepath.Join(appPets, "bigbluefish", "animations.json"))
	if err != nil {
		b.Fatal(err)
	}
	fishPol, err := NewPolicy(fishData)
	if err != nil {
		b.Fatal(err)
	}
	videoPack := &Pack{Policy: fishPol}

	sheetPacks, err := Load(os.DirFS("testdata/sheets"), "asset:pets")
	if err != nil {
		b.Fatal(err)
	}
	sheetPack := sheetPacks[0]
	sheetPack.Body.Width = 0

	b.Run("Video106", func(b *testing.B) {
		b.ReportAllocs()
		var sink bool
		for b.Loop() {
			sink = videoPack.painted()
		}
		_ = sink
	})
	b.Run("SheetPack", func(b *testing.B) {
		b.ReportAllocs()
		var sink bool
		for b.Loop() {
			sink = sheetPack.painted()
		}
		_ = sink
	})
}

func BenchmarkDistance(b *testing.B) {
	f := desktop.WindowFrame{X: 1000, Y: 600, Move: true, Width: 170, Height: 200}
	pts := []core.Point{
		{X: 1085, Y: 700},
		{X: 960, Y: 700},
		{X: 910, Y: 480},
		{X: 400, Y: 700},
	}
	b.ReportAllocs()
	var sink core.Points
	for i := 0; b.Loop(); i++ {
		sink += distance(f, pts[i&3])
	}
	_ = sink
}

func BenchmarkSheetFrameTick(b *testing.B) {
	packs, err := Load(os.DirFS("testdata/sheets"), "asset:pets")
	if err != nil {
		b.Fatal(err)
	}
	pack := packs[0]
	app := nsgotest.Start(b, func(cx *core.Scope) core.Node {
		return core.View{Children: []core.Node{
			ClipView{Pack: pack, Clip: "click", TestID: "clip", Style: core.Style{Width: core.Pt(120), Height: core.Pt(120)}},
		}}
	}, linux)
	app.Load("id:clip", strip)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		app.Advance(50 * time.Millisecond)
	}
}

func BenchmarkPetBoundary(b *testing.B) {
	fishData, err := os.ReadFile(filepath.Join(appPets, "bigbluefish", "animations.json"))
	if err != nil {
		b.Fatal(err)
	}
	pol, err := NewPolicy(fishData)
	if err != nil {
		b.Fatal(err)
	}
	pack := &Pack{
		ID:     "bigbluefish",
		Width:  200,
		Height: 200,
		Base:   "asset:pets/bigbluefish",
		Policy: pol,
	}
	pack.Clips.Greeting = pol.Rules[0].ID
	pack.Clips.Idle = "待机呼吸休闲"
	pack.Clips.Daily = pol.Rules[0].ID
	pack.Clips.DailyHour = (time.Now().Hour() + 12) % 24
	var p *Pet
	app := nsgotest.Start(b, func(cx *core.Scope) core.Node {
		p = New(cx, pack, Options{
			Context: func() Context {
				return Context{Now: time.Date(2026, 12, 22, 12, 30, 0, 0, time.UTC)}
			},
			Rand: rand.New(rand.NewPCG(1, 2)),
		})
		return p.View()
	}, linux)
	p.nextEvent = time.Now().Add(time.Hour)
	prevLog := log.Writer()
	log.SetOutput(io.Discard)
	b.Cleanup(func() { log.SetOutput(prevLog) })
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		app.Post(p.boundary)
		app.Settle()
	}
}

func BenchmarkPetDrag(b *testing.B) {
	packs, err := Load(os.DirFS("testdata/sheets"), "asset:pets")
	if err != nil {
		b.Fatal(err)
	}
	pack := packs[0]
	var p *Pet
	app := nsgotest.Start(b, func(cx *core.Scope) core.Node {
		p = New(cx, pack, Options{Window: true})
		cx.Post(p.Start)
		return p.View()
	}, linux)
	app.Load("id:sheet1", strip)
	ev := core.PanEvent{Phase: core.GestureChanged, ScreenPosition: core.Point{X: 500, Y: 300}}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; b.Loop(); i++ {
		if i&1023 == 0 {
			app.Window = app.Window[:0]
		}
		ev.ScreenPosition.X = core.Points(500 + (i & 63))
		p.dragTo(ev)
	}
}

func BenchmarkClipPlayerTick(b *testing.B) {
	var pl *clipPlayer
	app := nsgotest.Start(b, func(cx *core.Scope) core.Node {
		pl = &clipPlayer{
			cx:         cx,
			version:    core.NewSignal(cx, uint64(0)),
			onLoad:     func() {},
			onProgress: func(time.Duration) {},
			onEnd:      func() {},
			onError:    func(error) {},
			load:       1,
			free:       make(chan *image.RGBA, clipBuffers),
		}
		return core.Image{
			SourceFunc: func() core.ImageSource {
				v := pl.version.Get()
				if pl.shown == nil {
					return core.ImageSource{}
				}
				return core.ImageSource{Pixels: pl.shown, Version: v}
			},
		}
	}, linux)
	bufs := [clipBuffers]*image.RGBA{
		image.NewRGBA(image.Rect(0, 0, 2, 2)),
		image.NewRGBA(image.Rect(0, 0, 2, 2)),
		image.NewRGBA(image.Rect(0, 0, 2, 2)),
	}
	app.Post(func() {
		pl.deliver(1, readyFrame{at: 0, buf: bufs[0]})
	})
	app.Settle()
	pl.free <- bufs[1]
	pl.free <- bufs[2]
	at := 40 * time.Millisecond
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		buf := <-pl.free
		cur := at
		at += 40 * time.Millisecond
		app.Post(func() {
			pl.deliver(1, readyFrame{at: cur, buf: buf})
		})
		app.Advance(40 * time.Millisecond)
	}
}

func BenchmarkPetProgress(b *testing.B) {
	packs, err := Load(os.DirFS("testdata/sheets"), "asset:pets")
	if err != nil {
		b.Fatal(err)
	}
	pack := packs[0]
	var p *Pet
	app := nsgotest.Start(b, func(cx *core.Scope) core.Node {
		p = New(cx, pack, Options{Window: true})
		return p.View()
	}, linux)
	p.phase = phaseOutbound
	p.move = &movement{
		rule:    Rule{MoveKind: "Run"},
		origin:  core.Point{X: 500, Y: 300},
		start:   500,
		end:     430,
		lead:    1.75,
		invSpan: 1.0 / (10.0 - 1.75 - 4.8),
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; b.Loop(); i++ {
		if i&1023 == 0 {
			app.Window = app.Window[:0]
		}
		pos := time.Duration(1800+(i&63)*50) * time.Millisecond
		p.progress(pos)
	}
}

func BenchmarkRGBABufPool(b *testing.B) {
	const w, h = 640, 360
	// Prime once so steady-state clip restart reuse is measured.
	putRGBABuf(getRGBABuf(w, h))
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		buf := getRGBABuf(w, h)
		putRGBABuf(buf)
	}
}

func BenchmarkNewPolicy(b *testing.B) {
	data, err := os.ReadFile(filepath.Join(appPets, "bigbluefish", "animations.json"))
	if err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		pol, err := NewPolicy(data)
		if err != nil {
			b.Fatal(err)
		}
		if len(pol.Rules) == 0 {
			b.Fatal("empty policy")
		}
	}
}

func BenchmarkLoadPacks(b *testing.B) {
	fsys := os.DirFS(appPets)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		packs, err := Load(fsys, "asset:pets")
		if err != nil {
			b.Fatal(err)
		}
		if len(packs) == 0 {
			b.Fatal("no packs")
		}
	}
}

func BenchmarkLoadDemuxedClipCached(b *testing.B) {
	path := filepath.Join(appPets, "bigbluefish", "webm", "待机呼吸休闲.webm")
	if _, err := loadDemuxedClip(path); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		c, err := loadDemuxedClip(path)
		if err != nil {
			b.Fatal(err)
		}
		if len(c.frames) == 0 {
			b.Fatal("empty clip")
		}
	}
}
