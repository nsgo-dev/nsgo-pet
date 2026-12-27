package pet

import (
	"bytes"
	"image"
	"math"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

func refToRGBA(p *yuvPlanes, dst *image.RGBA, a *yuvPlanes) {
	m := bt601Limited
	switch {
	case p.bt709 && p.fullRange:
		m = bt709Full
	case p.bt709:
		m = bt709Limited
	case p.fullRange:
		m = bt601Full
	}
	var black int32 = 16
	if p.fullRange {
		black = 0
	}
	w, h := dst.Rect.Dx(), dst.Rect.Dy()
	for row := range h {
		ys := p.y[row*p.yStride:]
		us := p.u[(row/2)*p.uStride:]
		vs := p.v[(row/2)*p.vStride:]
		var as []byte
		if a != nil {
			as = a.y[row*a.yStride:]
		}
		out := dst.Pix[row*dst.Stride : row*dst.Stride+4*w]
		for col := range w {
			alpha := int32(255)
			if as != nil {
				alpha = int32(as[col])
			}
			px := out[4*col : 4*col+4 : 4*col+4]
			if alpha == 0 {
				px[0], px[1], px[2], px[3] = 0, 0, 0, 0
				continue
			}
			c := m.y * (int32(ys[col]) - black)
			d := int32(us[col/2]) - 128
			e := int32(vs[col/2]) - 128
			r := clamp8((c + m.rv*e + 128) >> 8)
			g := clamp8((c - m.gu*d - m.gv*e + 128) >> 8)
			b := clamp8((c + m.bu*d + 128) >> 8)
			if alpha < 255 {
				r, g, b = (r*alpha+127)/255, (g*alpha+127)/255, (b*alpha+127)/255
			}
			px[0], px[1], px[2], px[3] = uint8(r), uint8(g), uint8(b), uint8(alpha)
		}
	}
}

func TestToRGBABitExactParity(t *testing.T) {
	rnd := rand.New(rand.NewPCG(42, 99))
	sizes := [][2]int{
		{1, 1}, {1, 5}, {5, 1}, {2, 2}, {3, 3}, {7, 5}, {8, 2}, {9, 9}, {15, 11}, {17, 13}, {32, 16}, {33, 19},
	}
	for _, sz := range sizes {
		w, h := sz[0], sz[1]
		cw, ch := (w+1)/2, (h+1)/2
		// Exercise padded strides too.
		yStride := w + 3
		uStride := cw + 2
		vStride := cw + 5
		aStride := w + 7

		y := make([]byte, yStride*h)
		u := make([]byte, uStride*ch)
		v := make([]byte, vStride*ch)
		for i := range y {
			y[i] = byte(rnd.IntN(256))
		}
		for i := range u {
			u[i] = byte(rnd.IntN(256))
		}
		for i := range v {
			v[i] = byte(rnd.IntN(256))
		}

		alphaPatterns := []*yuvPlanes{nil}
		for _, mode := range []int{0, 1, 2, 3} {
			ay := make([]byte, aStride*h)
			for row := range h {
				for col := range w {
					idx := row*aStride + col
					switch mode {
					case 0: // all transparent
						ay[idx] = 0
					case 1: // all opaque
						ay[idx] = 255
					case 2: // mixed runs of 0, 255, and semi-transparent
						switch (col / 8) % 3 {
						case 0:
							ay[idx] = 0
						case 1:
							ay[idx] = 255
						default:
							ay[idx] = byte(rnd.IntN(256))
						}
					case 3: // completely random alpha
						ay[idx] = byte(rnd.IntN(256))
					}
				}
			}
			alphaPatterns = append(alphaPatterns, &yuvPlanes{width: w, height: h, y: ay, yStride: aStride})
		}

		for _, bt709 := range []bool{false, true} {
			for _, fullRange := range []bool{false, true} {
				p := &yuvPlanes{
					width: w, height: h,
					y: y, u: u, v: v,
					yStride: yStride, uStride: uStride, vStride: vStride,
					bt709: bt709, fullRange: fullRange,
				}
				for ai, a := range alphaPatterns {
					got := image.NewRGBA(image.Rect(0, 0, w, h))
					want := image.NewRGBA(image.Rect(0, 0, w, h))
					// Pre-fill with non-zero sentinel to verify zero-alpha writes actually clear pixels.
					for i := range got.Pix {
						got.Pix[i] = 0xAA
						want.Pix[i] = 0xAA
					}
					p.toRGBA(got, a)
					refToRGBA(p, want, a)
					if !bytes.Equal(got.Pix, want.Pix) {
						t.Fatalf("size %dx%d bt709=%v full=%v alpha=%d: pixel mismatch", w, h, bt709, fullRange, ai)
					}
				}
			}
		}
	}
}

func TestPremul8ExactAllValues(t *testing.T) {
	for v := int32(0); v <= 255; v++ {
		for alpha := int32(1); alpha <= 254; alpha++ {
			n := v*alpha + 127
			got := (n + 1 + (n >> 8)) >> 8
			want := n / 255
			if got != want {
				t.Fatalf("v=%d alpha=%d: got %d, want %d", v, alpha, got, want)
			}
		}
	}
}

func TestDaysFromCivilAndFestivalDistanceParity(t *testing.T) {
	refFestivals := map[string][]struct {
		m time.Month
		d int
	}{
		"Christmas":        {{time.December, 25}},
		"Halloween":        {{time.October, 31}},
		"ValentineOrMay20": {{time.February, 14}, {time.May, 20}},
	}
	refDist := func(tm time.Time, festival string) float64 {
		days, ok := refFestivals[festival]
		if !ok {
			return math.Inf(1)
		}
		today := time.Date(tm.Year(), tm.Month(), tm.Day(), 0, 0, 0, 0, time.UTC)
		best := math.Inf(1)
		for y := tm.Year() - 1; y <= tm.Year()+1; y++ {
			for _, f := range days {
				day := time.Date(y, f.m, f.d, 0, 0, 0, 0, time.UTC)
				best = math.Min(best, math.Abs(today.Sub(day).Hours()/24))
			}
		}
		return best
	}

	// Verify every day across a full 400-year Gregorian cycle (2000..2399).
	cur := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2400, 1, 1, 0, 0, 0, 0, time.UTC)
	for cur.Before(end) {
		y, m, d := cur.Date()
		gotDays := daysFromCivil(y, int(m), d)
		wantDays := cur.Unix() / 86400
		if gotDays != wantDays {
			t.Fatalf("%s: daysFromCivil=%d, want %d", cur.Format(time.DateOnly), gotDays, wantDays)
		}
		for _, fest := range []string{"Christmas", "Halloween", "ValentineOrMay20", "MidAutumn"} {
			got := festivalDistanceDays(gotDays, y, fest)
			want := refDist(cur, fest)
			if got != want && !(math.IsInf(got, 1) && math.IsInf(want, 1)) {
				t.Fatalf("%s %s: got %v, want %v", cur.Format(time.DateOnly), fest, got, want)
			}
		}
		cur = cur.AddDate(0, 0, 1)
	}
}

func TestPolicyChooseUnindexedAndOverflow(t *testing.T) {
	// Unindexed struct literal fallback.
	unindexed := &Policy{
		Rules: []Rule{
			{ID: "a", Pool: "Idle", Weight: 10},
			{ID: "b", Pool: "Event", Weight: 50, Frames: 4, FrameMs: 100},
		},
		byID: map[string]Rule{},
	}
	if !unindexed.hasSheets() || !unindexed.hasVideos() {
		t.Fatalf("unindexed hasSheets=%v hasVideos=%v, want true/true", unindexed.hasSheets(), unindexed.hasVideos())
	}
	rnd := rand.New(rand.NewPCG(7, 8))
	ctx := Context{Now: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)}
	r, ok := unindexed.Choose("Event", ctx, rnd)
	if !ok || r.ID != "b" {
		t.Fatalf("unindexed Choose = %+v, %v", r, ok)
	}

	// Overflow past the 128-entry stack buffer.
	rules := make([]Rule, 200)
	byPool := make([]int, 200)
	for i := range rules {
		rules[i] = Rule{ID: "r" + string(rune('A'+i%26)), Pool: "Event", Weight: float64(i + 1)}
		byPool[i] = i
	}
	large := &Policy{
		Rules:   rules,
		byPool:  map[string][]int{"Event": byPool},
		indexed: true,
	}
	for range 50 {
		if _, ok := large.Choose("Event", ctx, rnd); !ok {
			t.Fatal("large pool Choose failed")
		}
	}
	if _, ok := large.Choose("Missing", ctx, rnd); ok {
		t.Fatal("missing pool returned ok=true")
	}
}

func TestIsCodingAppParity(t *testing.T) {
	origList := []string{
		"com.microsoft.VSCode", "com.apple.dt.Xcode", "com.jetbrains.", "dev.zed.Zed", "com.todesktop.230313mzl4w4u92",
		"com.apple.Terminal", "com.googlecode.iterm2", "dev.warp.", "com.mitchellh.ghostty", "net.kovidgoyal.kitty",
		"code", "Code.exe", "idea", "WindowsTerminal.exe", "org.gnome.Terminal",
	}
	ref := func(id string) bool {
		for _, c := range origList {
			if id == c || strings.HasSuffix(c, ".") && strings.HasPrefix(id, c) || strings.HasSuffix(id, `\`+c) || strings.HasSuffix(id, "/"+c) {
				return true
			}
		}
		return false
	}
	inputs := []string{
		"",
		"com.microsoft.VSCode",
		"com.jetbrains.",
		"com.jetbrains.goland",
		"dev.warp.Warp-Stable",
		"foo/com.jetbrains.",
		`foo\com.jetbrains.`,
		"foo/com.jetbrains.goland",
		`/usr/bin/code`,
		`C:\Program Files\Microsoft VS Code\Code.exe`,
		`C:\Windows\System32\WindowsTerminal.exe`,
		"mycode",
		"Code.exe.bak",
		"com.apple.Safari",
		"/",
		`\`,
		"code/",
	}
	for _, id := range inputs {
		if got, want := isCodingApp(id), ref(id); got != want {
			t.Errorf("isCodingApp(%q) = %v, want %v", id, got, want)
		}
	}
}

func TestClipPlayerRingBufferAndCache(t *testing.T) {
	var pl *clipPlayer
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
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
		return core.View{}
	}, linux)

	bufs := [clipBuffers]*image.RGBA{
		image.NewRGBA(image.Rect(0, 0, 2, 2)),
		image.NewRGBA(image.Rect(0, 0, 2, 2)),
		image.NewRGBA(image.Rect(0, 0, 2, 2)),
	}
	app.Post(func() { pl.deliver(1, readyFrame{at: 0, buf: bufs[0]}) })
	app.Settle()
	pl.free <- bufs[1]
	pl.free <- bufs[2]

	// Wrap around the ring buffer many times and verify FIFO ordering and no retained pointers.
	for i := 1; i <= 20; i++ {
		buf := <-pl.free
		at := time.Duration(i) * 40 * time.Millisecond
		app.Post(func() { pl.deliver(1, readyFrame{at: at, buf: buf}) })
		app.Advance(40 * time.Millisecond)
		if pl.readyLen != 0 {
			t.Fatalf("step %d: readyLen = %d, want 0", i, pl.readyLen)
		}
		for s := range pl.ready {
			if pl.ready[s].buf != nil {
				t.Fatalf("step %d: slot %d retained *image.RGBA after pop", i, s)
			}
		}
	}

	// Verify open clears cachedClip when source changes and keeps it on restart.
	fake := &clip{width: 2, height: 2}
	app.Post(func() {
		pl.cachedSource, pl.cachedClip = "asset:a.webm", fake
		pl.source = "asset:a.webm"
		// Changing to empty source invalidates cache.
		pl.open("")
	})
	app.Settle()
	if pl.cachedClip != nil || pl.cachedSource != "" {
		t.Fatalf("open(\"\") did not clear cachedClip: %q, %v", pl.cachedSource, pl.cachedClip)
	}
}

func TestDistanceAxisAndInterior(t *testing.T) {
	f := desktop.WindowFrame{X: 100, Y: 200, Width: 50, Height: 60}
	cases := []struct {
		pt   core.Point
		want core.Points
	}{
		{core.Point{X: 125, Y: 230}, 0},
		{core.Point{X: 100, Y: 200}, 0},
		{core.Point{X: 150, Y: 260}, 0},
		{core.Point{X: 80, Y: 230}, 20},
		{core.Point{X: 190, Y: 230}, 40},
		{core.Point{X: 125, Y: 170}, 30},
		{core.Point{X: 125, Y: 300}, 40},
		{core.Point{X: 97, Y: 196}, 5},
	}
	for _, tc := range cases {
		if got := distance(f, tc.pt); got != tc.want {
			t.Errorf("distance(%v) = %v, want %v", tc.pt, got, tc.want)
		}
	}
}
