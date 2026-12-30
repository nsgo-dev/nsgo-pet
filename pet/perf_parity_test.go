package pet

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/at-wat/ebml-go"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

type webmFile struct {
	Segment struct {
		Info struct {
			TimecodeScale uint64  `ebml:"TimecodeScale"`
			Duration      float64 `ebml:"Duration"`
		} `ebml:"Info"`
		Tracks struct {
			TrackEntry []struct {
				TrackNumber     uint64 `ebml:"TrackNumber"`
				TrackType       uint64 `ebml:"TrackType"`
				CodecID         string `ebml:"CodecID"`
				DefaultDuration uint64 `ebml:"DefaultDuration"`
				Video           *struct {
					PixelWidth  uint64 `ebml:"PixelWidth"`
					PixelHeight uint64 `ebml:"PixelHeight"`
				} `ebml:"Video"`
			} `ebml:"TrackEntry"`
		} `ebml:"Tracks"`
		Cluster []struct {
			Timecode    uint64       `ebml:"Timecode"`
			SimpleBlock []ebml.Block `ebml:"SimpleBlock"`
			BlockGroup  []struct {
				Block          ebml.Block `ebml:"Block"`
				BlockAdditions struct {
					BlockMore []struct {
						BlockAddID      uint64 `ebml:"BlockAddID"`
						BlockAdditional []byte `ebml:"BlockAdditional"`
					} `ebml:"BlockMore"`
				} `ebml:"BlockAdditions"`
			} `ebml:"BlockGroup"`
		} `ebml:"Cluster"`
	} `ebml:"Segment"`
}

func demuxClipEBML(data []byte) (*clip, error) {
	var f webmFile
	if err := ebml.Unmarshal(bytes.NewReader(data), &f, ebml.WithIgnoreUnknown(true)); err != nil {
		return nil, err
	}
	s := &f.Segment
	scale := s.Info.TimecodeScale
	if scale == 0 {
		scale = 1_000_000
	}
	c := &clip{}
	var track, frameDuration uint64
	for _, t := range s.Tracks.TrackEntry {
		if t.TrackType == trackVideo && t.Video != nil {
			if t.CodecID != "V_VP9" {
				return nil, fmt.Errorf("the video is %s, not VP9", t.CodecID)
			}
			track, frameDuration = t.TrackNumber, t.DefaultDuration
			c.width, c.height = int(t.Video.PixelWidth), int(t.Video.PixelHeight)
			break
		}
	}
	if track == 0 {
		return nil, errors.New("no video track")
	}
	nFrames := 0
	for i := range s.Cluster {
		nFrames += len(s.Cluster[i].SimpleBlock) + len(s.Cluster[i].BlockGroup)
	}
	c.frames = make([]clipFrame, 0, nFrames)
	sorted := true
	var prevAt time.Duration
	add := func(cluster uint64, b ebml.Block, alpha []byte) error {
		if b.TrackNumber != track {
			return nil
		}
		if len(b.Data) != 1 {
			return fmt.Errorf("a video block holds %d frames, not one", len(b.Data))
		}
		at := time.Duration((int64(cluster) + int64(b.Timecode)) * int64(scale))
		if len(c.frames) > 0 && at < prevAt {
			sorted = false
		}
		prevAt = at
		c.frames = append(c.frames, clipFrame{at: at, color: b.Data[0], alpha: alpha})
		return nil
	}
	for i := range s.Cluster {
		cl := &s.Cluster[i]
		for j := range cl.SimpleBlock {
			if err := add(cl.Timecode, cl.SimpleBlock[j], nil); err != nil {
				return nil, err
			}
		}
		for j := range cl.BlockGroup {
			g := &cl.BlockGroup[j]
			var alpha []byte
			for k := range g.BlockAdditions.BlockMore {
				m := &g.BlockAdditions.BlockMore[k]
				if m.BlockAddID == alphaAddID || m.BlockAddID == 0 {
					alpha = m.BlockAdditional
				}
			}
			if err := add(cl.Timecode, g.Block, alpha); err != nil {
				return nil, err
			}
		}
	}
	if len(c.frames) == 0 {
		return nil, errors.New("no video frames")
	}
	if !sorted {
		slices.SortStableFunc(c.frames, func(a, b clipFrame) int { return cmp.Compare(a.at, b.at) })
	}
	last := c.frames[len(c.frames)-1].at
	switch {
	case s.Info.Duration > 0:
		c.duration = time.Duration(s.Info.Duration * float64(scale))
	case frameDuration > 0:
		c.duration = last + time.Duration(frameDuration)
	case len(c.frames) > 1:
		c.duration = last + last/time.Duration(len(c.frames)-1)
	}
	c.duration = max(c.duration, last)
	return c, nil
}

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
			r := int32(clamp8((c + m.rv*e + 128) >> 8))
			g := int32(clamp8((c - m.gu*d - m.gv*e + 128) >> 8))
			b := int32(clamp8((c + m.bu*d + 128) >> 8))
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
		for alpha := int32(0); alpha <= 255; alpha++ {
			want := (v*alpha + 127) / 255
			if alpha == 0 {
				want = 0
			}
			px := packPremul(uint8(v), uint8(255-v), uint8(v>>1), uint8(alpha))
			gotR := int32(px & 0xff)
			gotG := int32((px >> 8) & 0xff)
			gotB := int32((px >> 16) & 0xff)
			gotA := int32((px >> 24) & 0xff)
			wantG := ((255-v)*alpha + 127) / 255
			wantB := ((v>>1)*alpha + 127) / 255
			if alpha == 0 {
				wantG, wantB = 0, 0
			}
			if gotR != want || gotG != wantG || gotB != wantB || gotA != alpha {
				t.Fatalf("v=%d alpha=%d: got (%d,%d,%d,%d), want (%d,%d,%d,%d)", v, alpha, gotR, gotG, gotB, gotA, want, wantG, wantB, alpha)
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
			gotFast := festivalDistanceByDate(y, m, d, fest)
			want := refDist(cur, fest)
			if got != want && !(math.IsInf(got, 1) && math.IsInf(want, 1)) {
				t.Fatalf("%s %s: got %v, want %v", cur.Format(time.DateOnly), fest, got, want)
			}
			if gotFast != want && !(math.IsInf(gotFast, 1) && math.IsInf(want, 1)) {
				t.Fatalf("%s %s: festivalDistanceByDate=%v, want %v", cur.Format(time.DateOnly), fest, gotFast, want)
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
		byID: map[string]int32{},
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

func TestDistanceSqrtHypotParity(t *testing.T) {
	f := desktop.WindowFrame{X: 100, Y: 200, Width: 170, Height: 200}
	rnd := rand.New(rand.NewPCG(123, 456))
	for range 500 {
		pt := core.Point{
			X: core.Points(rnd.Float64()*4000 - 1000),
			Y: core.Points(rnd.Float64()*3000 - 1000),
		}
		got := distance(f, pt)
		dx := max(f.X-pt.X, pt.X-f.X-f.Width, 0)
		dy := max(f.Y-pt.Y, pt.Y-f.Y-f.Height, 0)
		want := core.Points(math.Hypot(float64(dx), float64(dy)))
		if got != want {
			t.Fatalf("pt=%v: distance=%v, hypot=%v", pt, got, want)
		}
	}
}

func TestDemuxClipZeroCopyParity(t *testing.T) {
	packs, err := LoadDir(appPets)
	if err != nil {
		t.Fatal(err)
	}
	assertSameClip := func(t *testing.T, label string, data []byte) {
		t.Helper()
		got, errGot := demuxClip(data)
		want, errWant := demuxClipEBML(data)
		if (errGot != nil) != (errWant != nil) {
			t.Fatalf("%s: errGot=%v, errWant=%v", label, errGot, errWant)
		}
		if errGot != nil {
			return
		}
		if got.width != want.width || got.height != want.height || got.duration != want.duration || len(got.frames) != len(want.frames) {
			t.Fatalf("%s: header got (%dx%d dur=%v n=%d), want (%dx%d dur=%v n=%d)",
				label, got.width, got.height, got.duration, len(got.frames), want.width, want.height, want.duration, len(want.frames))
		}
		for i := range want.frames {
			if got.frames[i].at != want.frames[i].at ||
				!bytes.Equal(got.frames[i].color, want.frames[i].color) ||
				!bytes.Equal(got.frames[i].alpha, want.frames[i].alpha) {
				t.Fatalf("%s frame %d mismatch: got at=%v color=%d alpha=%d, want at=%v color=%d alpha=%d",
					label, i, got.frames[i].at, len(got.frames[i].color), len(got.frames[i].alpha),
					want.frames[i].at, len(want.frames[i].color), len(want.frames[i].alpha))
			}
		}
	}

	// Verify bit-for-bit parity against ebml.Unmarshal across every shipped clip.
	checked := 0
	for _, pk := range packs {
		for _, r := range pk.Policy.Rules {
			if r.sheet() {
				continue
			}
			p := clipPath(pk.Base + "/webm/" + r.File)
			data, err := os.ReadFile(p)
			if err != nil {
				t.Fatalf("%s: %v", p, err)
			}
			assertSameClip(t, pk.ID+"/"+r.ID, data)
			checked++
		}
	}
	if checked == 0 {
		t.Fatal("checked 0 clips")
	}

	// Edge cases: mixed SimpleBlock + BlockGroup, negative relative timecode, out-of-order frames, non-video track, non-VP9, corrupt input.
	t.Run("SyntheticEdgeCases", func(t *testing.T) {
		var f webmFile
		f.Segment.Info.TimecodeScale = 500_000
		f.Segment.Info.Duration = 200.5
		type trackEntry = struct {
			TrackNumber     uint64 `ebml:"TrackNumber"`
			TrackType       uint64 `ebml:"TrackType"`
			CodecID         string `ebml:"CodecID"`
			DefaultDuration uint64 `ebml:"DefaultDuration"`
			Video           *struct {
				PixelWidth  uint64 `ebml:"PixelWidth"`
				PixelHeight uint64 `ebml:"PixelHeight"`
			} `ebml:"Video"`
		}
		f.Segment.Tracks.TrackEntry = []trackEntry{
			{TrackNumber: 1, TrackType: 2, CodecID: "A_OPUS"},
			{TrackNumber: 2, TrackType: trackVideo, CodecID: "V_VP9", DefaultDuration: 33_333_333, Video: &struct {
				PixelWidth  uint64 `ebml:"PixelWidth"`
				PixelHeight uint64 `ebml:"PixelHeight"`
			}{PixelWidth: 16, PixelHeight: 8}},
		}
		f.Segment.Cluster = append(f.Segment.Cluster, struct {
			Timecode    uint64       `ebml:"Timecode"`
			SimpleBlock []ebml.Block `ebml:"SimpleBlock"`
			BlockGroup  []struct {
				Block          ebml.Block `ebml:"Block"`
				BlockAdditions struct {
					BlockMore []struct {
						BlockAddID      uint64 `ebml:"BlockAddID"`
						BlockAdditional []byte `ebml:"BlockAdditional"`
					} `ebml:"BlockMore"`
				} `ebml:"BlockAdditions"`
			} `ebml:"BlockGroup"`
		}{
			Timecode: 100,
			SimpleBlock: []ebml.Block{
				{TrackNumber: 1, Timecode: 0, Data: [][]byte{{0x99}}}, // audio ignored
				{TrackNumber: 2, Timecode: 20, Data: [][]byte{{0x01, 0x02}}},
				{TrackNumber: 2, Timecode: -10, Data: [][]byte{{0x03}}}, // out of order & negative rel timecode
			},
		})
		f.Segment.Cluster[0].BlockGroup = append(f.Segment.Cluster[0].BlockGroup, struct {
			Block          ebml.Block `ebml:"Block"`
			BlockAdditions struct {
				BlockMore []struct {
					BlockAddID      uint64 `ebml:"BlockAddID"`
					BlockAdditional []byte `ebml:"BlockAdditional"`
				} `ebml:"BlockMore"`
			} `ebml:"BlockAdditions"`
		}{
			Block: ebml.Block{TrackNumber: 2, Timecode: 5, Data: [][]byte{{0x04, 0x05}}},
			BlockAdditions: struct {
				BlockMore []struct {
					BlockAddID      uint64 `ebml:"BlockAddID"`
					BlockAdditional []byte `ebml:"BlockAdditional"`
				} `ebml:"BlockMore"`
			}{
				BlockMore: []struct {
					BlockAddID      uint64 `ebml:"BlockAddID"`
					BlockAdditional []byte `ebml:"BlockAdditional"`
				}{
					{BlockAddID: 2, BlockAdditional: []byte{0xff}},
					{BlockAddID: 1, BlockAdditional: []byte{0xaa, 0xbb}},
				},
			},
		})
		var buf bytes.Buffer
		if err := ebml.Marshal(&f, &buf); err != nil {
			t.Fatal(err)
		}
		assertSameClip(t, "synthetic", buf.Bytes())

		// Non-VP9 codec returns error.
		f.Segment.Tracks.TrackEntry[1].CodecID = "V_VP8"
		buf.Reset()
		if err := ebml.Marshal(&f, &buf); err != nil {
			t.Fatal(err)
		}
		assertSameClip(t, "non-vp9", buf.Bytes())

		// Truncated input returns error.
		assertSameClip(t, "truncated", buf.Bytes()[:10])
		assertSameClip(t, "empty", nil)

		// Unknown-size Segment & Cluster with 4-byte float32 Duration.
		var raw bytes.Buffer
		// Segment (0x18538067) with unknown size (0x01FFFFFFFFFFFFFF)
		raw.Write([]byte{0x18, 0x53, 0x80, 0x67, 0x01, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff})
		// Info (0x1549A966) size 7: Duration (0x4489) size 4 float32(42.5)
		var f32 [4]byte
		binary.BigEndian.PutUint32(f32[:], math.Float32bits(42.5))
		raw.Write([]byte{0x15, 0x49, 0xa9, 0x66, 0x87, 0x44, 0x89, 0x84})
		raw.Write(f32[:])
		// Tracks (0x1654AE6B) containing TrackEntry with VP9 4x4
		te := []byte{
			0xd7, 0x81, 0x01, // TrackNumber = 1
			0x83, 0x81, 0x01, // TrackType = 1
			0x86, 0x85, 'V', '_', 'V', 'P', '9', // CodecID = V_VP9
			0xe0, 0x86, 0xb0, 0x81, 0x04, 0xba, 0x81, 0x04, // Video 4x4
		}
		raw.Write([]byte{0x16, 0x54, 0xae, 0x6b, byte(0x80 | (len(te) + 2)), 0xae, byte(0x80 | len(te))})
		raw.Write(te)
		// Unknown-size Cluster (0x1F43B675) + SimpleBlock (track 1, tc 0, flags 0, data 0xde, 0xad)
		raw.Write([]byte{0x1f, 0x43, 0xb6, 0x75, 0xff, 0xe7, 0x81, 0x0a, 0xa3, 0x86, 0x81, 0x00, 0x00, 0x00, 0xde, 0xad})
		c, err := demuxClip(raw.Bytes())
		if err != nil {
			t.Fatalf("unknown-size segment/cluster failed: %v", err)
		}
		if c.width != 4 || c.height != 4 || len(c.frames) != 1 || c.frames[0].at != 10*time.Millisecond || !bytes.Equal(c.frames[0].color, []byte{0xde, 0xad}) || c.duration != time.Duration(42.5*1_000_000) {
			t.Fatalf("unknown-size parsed unexpected clip: %+v", c)
		}
	})
}

func TestPolicyCompiledParityAllPacks(t *testing.T) {
	matches, err := filepath.Glob(filepath.Join(appPets, "*", "animations.json"))
	if err != nil || len(matches) == 0 {
		t.Fatalf("glob animations.json: %v (%d)", err, len(matches))
	}
	contexts := []Context{
		{Now: time.Date(2026, 1, 15, 2, 10, 0, 0, time.UTC)},
		{Now: time.Date(2026, 2, 14, 8, 30, 0, 0, time.UTC), Coding: true},
		{Now: time.Date(2026, 4, 10, 10, 56, 0, 0, time.UTC), Working: true},
		{Now: time.Date(2026, 5, 20, 12, 15, 0, 0, time.UTC), Coding: true, Working: true},
		{Now: time.Date(2026, 7, 15, 13, 30, 0, 0, time.UTC)},
		{Now: time.Date(2026, 10, 31, 18, 45, 0, 0, time.UTC), Working: true},
		{Now: time.Date(2026, 12, 22, 19, 0, 0, 0, time.UTC), Coding: true},
		{Now: time.Date(2026, 12, 25, 23, 30, 0, 0, time.UTC)},
	}
	pools := []string{"Event", "Idle", "Click", "Disabled", "Greeting", "Daily", "Missing"}
	for _, path := range matches {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		compiled, err := NewPolicy(data)
		if err != nil {
			t.Fatal(err)
		}
		ref := &Policy{Rules: compiled.Rules, byID: compiled.byID}
		for _, ctx := range contexts {
			ec := newEvalContext(ctx)
			for i := range compiled.Rules {
				r := compiled.Rules[i]
				got := compiled.Weight(r, ctx)
				want := weightRule(&r, &ec)
				if got != want {
					t.Fatalf("%s rule %q at %v: Weight=%v, want %v", filepath.Base(filepath.Dir(path)), r.ID, ctx.Now, got, want)
				}
			}
			for _, pool := range pools {
				r1 := rand.New(rand.NewPCG(11, 22))
				r2 := rand.New(rand.NewPCG(11, 22))
				for step := range 10 {
					gotR, gotOK := compiled.Choose(pool, ctx, r1)
					wantR, wantOK := ref.Choose(pool, ctx, r2)
					if gotOK != wantOK || gotR.ID != wantR.ID {
						t.Fatalf("%s pool %q step %d at %v: Choose=(%q,%v), want (%q,%v)",
							filepath.Base(filepath.Dir(path)), pool, step, ctx.Now, gotR.ID, gotOK, wantR.ID, wantOK)
					}
				}
			}
		}
	}
}

func TestClipPlayerStopDrainsFreeBuffers(t *testing.T) {
	pl := &clipPlayer{
		load: 3,
		free: make(chan *image.RGBA, clipBuffers),
	}
	for range clipBuffers {
		pl.free <- image.NewRGBA(image.Rect(0, 0, 4, 4))
	}
	pl.stop()
	if pl.load != 4 {
		t.Fatalf("stop() load = %d, want 4", pl.load)
	}
	if pl.free != nil {
		t.Fatal("stop() did not clear pl.free")
	}
}

func TestLoadDemuxedClipCache(t *testing.T) {
	src := filepath.Join(appPets, "bigbluefish", "webm", "待机呼吸休闲.webm")
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(t.TempDir(), "clip.webm")
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		t.Fatal(err)
	}
	c1, err := loadDemuxedClip(tmp)
	if err != nil {
		t.Fatal(err)
	}
	c2, err := loadDemuxedClip(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if c1 != c2 {
		t.Fatal("second loadDemuxedClip did not hit cache")
	}
	// Updating mtime invalidates the cache entry.
	future := time.Now().Add(5 * time.Second)
	if err := os.Chtimes(tmp, future, future); err != nil {
		t.Fatal(err)
	}
	c3, err := loadDemuxedClip(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if c3 == c1 {
		t.Fatal("loadDemuxedClip returned stale entry after mtime change")
	}
}

func TestPolicyUnknownFestivalStaticFolding(t *testing.T) {
	raw := []byte(`[
		{"Id": "tri-zero", "File": "a.webm", "Pool": "Event", "Weight": 0, "Festival": "MidAutumn", "RadiusDays": 7, "FestivalMode": "Triangle", "FestivalWeight": 1000},
		{"Id": "tri-pos", "File": "b.webm", "Pool": "Event", "Weight": 50, "Festival": "MidAutumn", "RadiusDays": 7, "FestivalMode": "Triangle", "FestivalWeight": 1000, "Meal": "Lunch", "MealBoost": 200},
		{"Id": "step-meal", "File": "c.webm", "Pool": "Event", "Weight": 50, "Festival": "MidAutumn", "RadiusDays": 7, "FestivalWeight": 1000, "Meal": "Lunch", "MealBoost": 200}
	]`)
	pol, err := NewPolicy(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(pol.eventPool.baseWeights) != 2 {
		t.Fatalf("eventPool baseWeights = %d, want 2 (tri-zero folded out)", len(pol.eventPool.baseWeights))
	}
	if len(pol.eventPool.mealDyn) != 1 || len(pol.eventPool.dyn) != 0 {
		t.Fatalf("eventPool mealDyn=%d dyn=%d, want 1/0", len(pol.eventPool.mealDyn), len(pol.eventPool.dyn))
	}
	ref := &Policy{Rules: pol.Rules, byID: pol.byID}
	ctx := Context{Now: time.Date(2026, 9, 25, 12, 0, 0, 0, time.UTC)}
	r1 := rand.New(rand.NewPCG(9, 10))
	r2 := rand.New(rand.NewPCG(9, 10))
	for range 50 {
		g, gok := pol.Choose("Event", ctx, r1)
		w, wok := ref.Choose("Event", ctx, r2)
		if gok != wok || g.ID != w.ID {
			t.Fatalf("Choose = (%q,%v), want (%q,%v)", g.ID, gok, w.ID, wok)
		}
	}
}

func TestPolicyCompiledNightOnlyAndOverflowParity(t *testing.T) {
	var b bytes.Buffer
	b.WriteString(`[`)
	for i := range 140 {
		if i > 0 {
			b.WriteByte(',')
		}
		switch i % 4 {
		case 0:
			fmt.Fprintf(&b, `{"Id":"r%d","File":"a.webm","Pool":"Event","Weight":%d}`, i, 10+i)
		case 1:
			fmt.Fprintf(&b, `{"Id":"r%d","File":"a.webm","Pool":"Event","Weight":%d,"Meal":"Lunch","MealBoost":50}`, i, 10+i)
		case 2:
			fmt.Fprintf(&b, `{"Id":"r%d","File":"a.webm","Pool":"Event","Weight":%d,"WorkKind":"Coding","WorkWeight":200}`, i, 10+i)
		case 3:
			fmt.Fprintf(&b, `{"Id":"r%d","File":"a.webm","Pool":"Event","Weight":%d,"NightOnly":true}`, i, 10+i)
		}
	}
	b.WriteString(`,{"Id":"idle-day","File":"a.webm","Pool":"Idle","Weight":100},{"Id":"idle-night","File":"a.webm","Pool":"Idle","Weight":40,"NightOnly":true}]`)
	pol, err := NewPolicy(b.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	ref := &Policy{Rules: pol.Rules, byID: pol.byID}
	contexts := []Context{
		{Now: time.Date(2026, 6, 15, 12, 30, 0, 0, time.UTC), Coding: true},
		{Now: time.Date(2026, 6, 15, 23, 30, 0, 0, time.UTC)},
	}
	for _, ctx := range contexts {
		for _, pool := range []string{"Event", "Idle"} {
			r1 := rand.New(rand.NewPCG(31, 42))
			r2 := rand.New(rand.NewPCG(31, 42))
			for step := range 25 {
				g, gok := pol.Choose(pool, ctx, r1)
				w, wok := ref.Choose(pool, ctx, r2)
				if gok != wok || g.ID != w.ID {
					t.Fatalf("pool=%s step=%d ctx=%v: got (%q,%v), want (%q,%v)", pool, step, ctx.Now, g.ID, gok, w.ID, wok)
				}
			}
		}
	}
}

func TestUniformAlphaWordAllBytes(t *testing.T) {
	for a := range 256 {
		var buf [8]byte
		binary.LittleEndian.PutUint64(buf[:], uniformAlphaWord[a])
		for i, v := range buf {
			if int(v) != a {
				t.Fatalf("uniformAlphaWord[%d] byte %d = %d", a, i, v)
			}
		}
	}
}

func TestYUVLUTShiftedRangeNoOverflow(t *testing.T) {
	luts := []*yuvLUT{&bt601LimitedLUT, &bt709LimitedLUT, &bt601FullLUT, &bt709FullLUT}
	for li, lut := range luts {
		for _, y := range []byte{0, 16, 128, 235, 255} {
			cy := lut.y[y]
			for _, u := range []byte{0, 16, 128, 240, 255} {
				bu := lut.bu[u]
				gu := lut.gu[u]
				for _, v := range []byte{0, 16, 128, 240, 255} {
					rv := lut.rv[v]
					gUV := gu + lut.gv[v]
					rIdx := (cy + rv) >> yuvIndexShift
					gIdx := (cy + gUV) >> yuvIndexShift
					bIdx := (cy + bu) >> yuvIndexShift
					if rIdx >= 1024 || gIdx >= 1024 || bIdx >= 1024 {
						t.Fatalf("lut=%d y=%d u=%d v=%d: out of range (%d,%d,%d)", li, y, u, v, rIdx, gIdx, bIdx)
					}
				}
			}
		}
	}
}

func TestUniformPremulClampTablesParity(t *testing.T) {
	for a := range 256 {
		pct := getPremulClampTables(uint8(a))
		for i := range 1024 {
			c := clampTab[i]
			want := packPremul(c, c, c, uint8(a))
			if a == 0 {
				want = 0
			}
			got := pct.r[i] | pct.g[i] | pct.b[i]
			if got != want {
				t.Fatalf("alpha=%d idx=%d: got %#08x, want %#08x", a, i, got, want)
			}
		}
	}
}
