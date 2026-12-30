package pet

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"slices"
	"sync/atomic"
	"time"

	"github.com/at-wat/ebml-go"
	"github.com/remko/go-mkvparse"
)

// clip is a WebM clip's VP9 frames as its file stores them: each frame's color picture and, in the block's additions, its alpha picture, a second VP9 stream.
type clip struct {
	width, height int
	frames        []clipFrame
	// duration is how long the clip plays, its last frame included.
	duration time.Duration
}

// clipFrame is one frame: when it shows, and its compressed color and alpha pictures; alpha is nil for a frame without one, which is opaque.
type clipFrame struct {
	at           time.Duration
	color, alpha []byte
}

// trackVideo is Matroska's TrackType of a video track.
const trackVideo = 1

// alphaAddID is the BlockAddID of the additions that hold a frame's alpha picture, as Matroska's AlphaMode 1 says. It is also BlockAddID's default, which a muxer may leave out; ebml-go fills in no defaults, so an absent BlockAddID reads as 0, which no BlockMore may have.
const alphaAddID = 1

// mkvClipHandler collects the VP9 video track and its alpha additions from a
// push-parsed Matroska/WebM stream using go-mkvparse and ebml.UnmarshalBlock.
type mkvClipHandler struct {
	mkvparse.DefaultHandler

	scale         uint64
	infoDuration  float64
	track         uint64
	foundVideo    bool
	frameDuration uint64
	width, height int

	// Active TrackEntry fields.
	tNum, tType, tDefDur uint64
	pw, ph               uint64
	tCodec               string
	hasVideo             bool

	// Active Cluster and BlockGroup fields.
	clusterTC    uint64
	clusterStart int
	bgBlock      []byte
	bgAlpha      []byte
	bgAddID      uint64
	bgAdditional []byte

	frames []clipFrame
	sorted bool
	prevAt time.Duration
	br     bytes.Reader
}

func (h *mkvClipHandler) HandleMasterBegin(id mkvparse.ElementID, info mkvparse.ElementInfo) (bool, error) {
	switch id {
	case mkvparse.SegmentElement, mkvparse.InfoElement, mkvparse.TracksElement, mkvparse.BlockAdditionsElement:
		return true, nil
	case mkvparse.TrackEntryElement:
		if h.foundVideo {
			return false, nil
		}
		h.tNum, h.tType, h.tDefDur, h.pw, h.ph = 0, 0, 0, 0, 0
		h.tCodec = ""
		h.hasVideo = false
		return true, nil
	case mkvparse.VideoElement:
		h.hasVideo = true
		return true, nil
	case mkvparse.ClusterElement:
		h.clusterTC = 0
		h.clusterStart = len(h.frames)
		return true, nil
	case mkvparse.BlockGroupElement:
		h.bgBlock = nil
		h.bgAlpha = nil
		return true, nil
	case mkvparse.BlockMoreElement:
		h.bgAddID = 0
		h.bgAdditional = nil
		return true, nil
	default:
		return false, nil
	}
}

func (h *mkvClipHandler) HandleMasterEnd(id mkvparse.ElementID, info mkvparse.ElementInfo) error {
	switch id {
	case mkvparse.TrackEntryElement:
		if !h.foundVideo && h.tType == trackVideo && h.hasVideo {
			if h.tCodec != "V_VP9" {
				return fmt.Errorf("the video is %s, not VP9", h.tCodec)
			}
			h.track, h.frameDuration = h.tNum, h.tDefDur
			h.width, h.height = int(h.pw), int(h.ph)
			h.foundVideo = true
		}
	case mkvparse.BlockMoreElement:
		if h.bgAddID == alphaAddID || h.bgAddID == 0 {
			h.bgAlpha = h.bgAdditional
		}
	case mkvparse.BlockGroupElement:
		if len(h.bgBlock) > 0 {
			if err := h.appendBlock(h.bgBlock, h.bgAlpha); err != nil {
				return err
			}
		}
	}
	return nil
}

func (h *mkvClipHandler) HandleInteger(id mkvparse.ElementID, value int64, info mkvparse.ElementInfo) error {
	switch id {
	case mkvparse.TimecodeScaleElement:
		if value != 0 {
			h.scale = uint64(value)
		}
	case mkvparse.TrackNumberElement:
		h.tNum = uint64(value)
	case mkvparse.TrackTypeElement:
		h.tType = uint64(value)
	case mkvparse.DefaultDurationElement:
		h.tDefDur = uint64(value)
	case mkvparse.PixelWidthElement:
		h.pw = uint64(value)
	case mkvparse.PixelHeightElement:
		h.ph = uint64(value)
	case mkvparse.TimecodeElement:
		v := uint64(value)
		if len(h.frames) > h.clusterStart && v != h.clusterTC {
			delta := time.Duration(int64(v-h.clusterTC) * int64(h.scale))
			for i := h.clusterStart; i < len(h.frames); i++ {
				h.frames[i].at += delta
			}
			h.sorted = false
		}
		h.clusterTC = v
	case mkvparse.BlockAddIDElement:
		h.bgAddID = uint64(value)
	}
	return nil
}

func (h *mkvClipHandler) HandleFloat(id mkvparse.ElementID, value float64, info mkvparse.ElementInfo) error {
	if id == mkvparse.DurationElement {
		h.infoDuration = value
	}
	return nil
}

func (h *mkvClipHandler) HandleString(id mkvparse.ElementID, value string, info mkvparse.ElementInfo) error {
	if id == mkvparse.CodecIDElement {
		h.tCodec = value
	}
	return nil
}

func (h *mkvClipHandler) HandleBinary(id mkvparse.ElementID, value []byte, info mkvparse.ElementInfo) error {
	switch id {
	case mkvparse.SimpleBlockElement:
		return h.appendBlock(value, nil)
	case mkvparse.BlockElement:
		h.bgBlock = value
	case mkvparse.BlockAdditionalElement:
		h.bgAdditional = value
	}
	return nil
}

func (h *mkvClipHandler) appendBlock(raw, alpha []byte) error {
	h.br.Reset(raw)
	b, err := ebml.UnmarshalBlock(&h.br, int64(len(raw)))
	if err != nil {
		return err
	}
	if b.TrackNumber != h.track {
		return nil
	}
	if len(b.Data) != 1 {
		return fmt.Errorf("a video block holds %d frames, not one", len(b.Data))
	}
	at := time.Duration((int64(h.clusterTC) + int64(b.Timecode)) * int64(h.scale))
	if len(h.frames) > 0 && at < h.prevAt {
		h.sorted = false
	}
	h.prevAt = at
	h.frames = append(h.frames, clipFrame{at: at, color: b.Data[0], alpha: alpha})
	return nil
}

// demuxClip reads the VP9 video track of a WebM file using go-mkvparse and ebml.UnmarshalBlock.
func demuxClip(data []byte) (*clip, error) {
	if len(data) == 0 {
		return nil, errors.New("no video track")
	}
	h := mkvClipHandler{
		scale:  1_000_000, // Matroska's default: timecodes in milliseconds.
		frames: make([]clipFrame, 0, min(max(len(data)/2048, 32), 1024)),
		sorted: true,
	}
	if err := mkvparse.Parse(bytes.NewReader(data), &h); err != nil {
		return nil, err
	}
	if h.track == 0 {
		return nil, errors.New("no video track")
	}
	if len(h.frames) == 0 {
		return nil, errors.New("no video frames")
	}
	if !h.sorted {
		slices.SortStableFunc(h.frames, func(a, b clipFrame) int { return cmp.Compare(a.at, b.at) })
	}
	c := &clip{
		width:  h.width,
		height: h.height,
		frames: h.frames,
	}
	last := c.frames[len(c.frames)-1].at
	switch {
	case h.infoDuration > 0:
		c.duration = time.Duration(h.infoDuration * float64(h.scale))
	case h.frameDuration > 0:
		c.duration = last + time.Duration(h.frameDuration)
	case len(c.frames) > 1:
		c.duration = last + last/time.Duration(len(c.frames)-1)
	}
	c.duration = max(c.duration, last)
	return c, nil
}

// yuvPlanes is a decoded 8-bit 4:2:0 picture: y at full size, u and v at half the width and height, rounded up.
type yuvPlanes struct {
	width, height             int
	y, u, v                   []byte
	yStride, uStride, vStride int
	// bt709 picks BT.709's matrix over BT.601's, and fullRange Y and chroma over 0 to 255 instead of 16 to 235 and 240.
	bt709, fullRange bool
}

// yuvMatrix is a YUV to RGB matrix in 8.8 fixed point: y is Y's factor, rv V's in red, gu and gv U's and V's in green, bu U's in blue.
type yuvMatrix struct{ y, rv, gu, gv, bu int32 }

var (
	bt601Limited = yuvMatrix{298, 409, 100, 208, 516}
	bt709Limited = yuvMatrix{298, 459, 55, 136, 541}
	bt601Full    = yuvMatrix{256, 359, 88, 183, 454}
	bt709Full    = yuvMatrix{256, 403, 48, 120, 475}
)

// yuvLUT holds precomputed 8.8 fixed-point YUV-to-RGB tables shifted left by
// 14 bits into uint32. y[v] folds the black-level offset, +128 rounding, and
// +clampOffset<<8 bias so every (y[Y] + chroma) sum stays in [0, 2^32) and
// (y[Y] + chroma) >> 22 is guaranteed to be in [0, 1023] without masking or
// bounds checks.
type yuvLUT struct {
	y  [256]uint32
	rv [256]uint32
	gu [256]uint32
	gv [256]uint32
	bu [256]uint32
}

const (
	clampOffset   = 384
	yuvShift      = 14
	yuvIndexShift = 8 + yuvShift
)

type premulClampTables struct {
	r     [1024]uint32
	g     [1024]uint32
	b     [1024]uint32
	alpha uint8
}

var (
	bt601LimitedLUT yuvLUT
	bt709LimitedLUT yuvLUT
	bt601FullLUT    yuvLUT
	bt709FullLUT    yuvLUT
	clampTab        [1024]uint8
	clampROpaque    [1024]uint32
	clampG          [1024]uint32
	clampB          [1024]uint32
	// uniformAlphaWord[a] holds 8 copies of byte a in little-endian order.
	uniformAlphaWord [256]uint64
	premulClampCache atomic.Pointer[premulClampTables]
)

func buildYUVLUT(m yuvMatrix, black int32) yuvLUT {
	var l yuvLUT
	bias := 128 - m.y*black + clampOffset<<8
	for i := range int32(256) {
		l.y[i] = uint32(m.y*i+bias) << yuvShift
		c := i - 128
		l.rv[i] = uint32(m.rv*c) << yuvShift
		l.gu[i] = uint32(-m.gu*c) << yuvShift
		l.gv[i] = uint32(-m.gv*c) << yuvShift
		l.bu[i] = uint32(m.bu*c) << yuvShift
	}
	return l
}

func init() {
	bt601LimitedLUT = buildYUVLUT(bt601Limited, 16)
	bt709LimitedLUT = buildYUVLUT(bt709Limited, 16)
	bt601FullLUT = buildYUVLUT(bt601Full, 0)
	bt709FullLUT = buildYUVLUT(bt709Full, 0)
	for i := range clampTab {
		v := i - clampOffset
		var c uint8
		if v < 0 {
			c = 0
		} else if v > 255 {
			c = 255
		} else {
			c = uint8(v)
		}
		clampTab[i] = c
		clampROpaque[i] = uint32(c) | 0xff000000
		clampG[i] = uint32(c) << 8
		clampB[i] = uint32(c) << 16
	}
	for a := range 256 {
		var b [8]byte
		for k := range b {
			b[k] = byte(a)
		}
		uniformAlphaWord[a] = binary.LittleEndian.Uint64(b[:])
	}
}

func getPremulClampTables(alpha uint8) *premulClampTables {
	if t := premulClampCache.Load(); t != nil && t.alpha == alpha {
		return t
	}
	t := &premulClampTables{alpha: alpha}
	a32 := uint32(alpha)
	aShift := a32 << 24
	for i := range clampOffset {
		t.r[i] = aShift
	}
	for v := range uint32(256) {
		x := v*a32 + 128
		p := (x + x>>8) >> 8
		idx := clampOffset + int(v)
		t.r[idx] = p | aShift
		t.g[idx] = p << 8
		t.b[idx] = p << 16
	}
	hiR := a32 | aShift
	hiG := a32 << 8
	hiB := a32 << 16
	for i := clampOffset + 256; i < len(t.r); i++ {
		t.r[i] = hiR
		t.g[i] = hiG
		t.b[i] = hiB
	}
	premulClampCache.Store(t)
	return t
}

// toRGBA writes the picture into dst, premultiplied as image.RGBA is, with alpha from the luma of a, the alpha stream's picture, or opaque where a is nil. dst and a are the picture's size.
func (p *yuvPlanes) toRGBA(dst *image.RGBA, a *yuvPlanes) {
	w, h := dst.Rect.Dx(), dst.Rect.Dy()
	if w <= 0 || h <= 0 {
		return
	}
	lut := &bt601LimitedLUT
	switch {
	case p.bt709 && p.fullRange:
		lut = &bt709FullLUT
	case p.bt709:
		lut = &bt709LimitedLUT
	case p.fullRange:
		lut = &bt601FullLUT
	}
	if a == nil {
		p.toRGBAOpaque(dst, lut, w, h)
		return
	}
	p.toRGBAAlpha(dst, a, lut, w, h)
}

func writeOpaqueSpan8(y0, y1, us, vs, out0, out1 []byte, lut *yuvLUT) {
	yTab := &lut.y
	rvTab, guTab, gvTab, buTab := &lut.rv, &lut.gu, &lut.gv, &lut.bu
	cR, cG, cB := &clampROpaque, &clampG, &clampB
	n := len(y0)
	for col := 0; col+8 <= n; col += 8 {
		cc := col >> 1
		o := col << 2
		pus := us[cc : cc+4]
		pvs := vs[cc : cc+4]
		py0 := y0[col : col+8]
		py1 := y1[col : col+8]
		o0 := out0[o : o+32]
		o1 := out1[o : o+32]
		_ = pus[3]
		_ = pvs[3]
		_ = py0[7]
		_ = py1[7]
		_ = o0[31]
		_ = o1[31]

		u0, v0 := pus[0], pvs[0]
		rvE, gUV, buD := rvTab[v0], guTab[u0]+gvTab[v0], buTab[u0]
		p00 := packOpaqueLUT(yTab[py0[0]], rvE, gUV, buD, cR, cG, cB)
		p01 := packOpaqueLUT(yTab[py0[1]], rvE, gUV, buD, cR, cG, cB)
		p10 := packOpaqueLUT(yTab[py1[0]], rvE, gUV, buD, cR, cG, cB)
		p11 := packOpaqueLUT(yTab[py1[1]], rvE, gUV, buD, cR, cG, cB)
		binary.LittleEndian.PutUint64(o0[0:8], uint64(p00)|uint64(p01)<<32)
		binary.LittleEndian.PutUint64(o1[0:8], uint64(p10)|uint64(p11)<<32)

		u1, v1 := pus[1], pvs[1]
		rvE, gUV, buD = rvTab[v1], guTab[u1]+gvTab[v1], buTab[u1]
		p00 = packOpaqueLUT(yTab[py0[2]], rvE, gUV, buD, cR, cG, cB)
		p01 = packOpaqueLUT(yTab[py0[3]], rvE, gUV, buD, cR, cG, cB)
		p10 = packOpaqueLUT(yTab[py1[2]], rvE, gUV, buD, cR, cG, cB)
		p11 = packOpaqueLUT(yTab[py1[3]], rvE, gUV, buD, cR, cG, cB)
		binary.LittleEndian.PutUint64(o0[8:16], uint64(p00)|uint64(p01)<<32)
		binary.LittleEndian.PutUint64(o1[8:16], uint64(p10)|uint64(p11)<<32)

		u2, v2 := pus[2], pvs[2]
		rvE, gUV, buD = rvTab[v2], guTab[u2]+gvTab[v2], buTab[u2]
		p00 = packOpaqueLUT(yTab[py0[4]], rvE, gUV, buD, cR, cG, cB)
		p01 = packOpaqueLUT(yTab[py0[5]], rvE, gUV, buD, cR, cG, cB)
		p10 = packOpaqueLUT(yTab[py1[4]], rvE, gUV, buD, cR, cG, cB)
		p11 = packOpaqueLUT(yTab[py1[5]], rvE, gUV, buD, cR, cG, cB)
		binary.LittleEndian.PutUint64(o0[16:24], uint64(p00)|uint64(p01)<<32)
		binary.LittleEndian.PutUint64(o1[16:24], uint64(p10)|uint64(p11)<<32)

		u3, v3 := pus[3], pvs[3]
		rvE, gUV, buD = rvTab[v3], guTab[u3]+gvTab[v3], buTab[u3]
		p00 = packOpaqueLUT(yTab[py0[6]], rvE, gUV, buD, cR, cG, cB)
		p01 = packOpaqueLUT(yTab[py0[7]], rvE, gUV, buD, cR, cG, cB)
		p10 = packOpaqueLUT(yTab[py1[6]], rvE, gUV, buD, cR, cG, cB)
		p11 = packOpaqueLUT(yTab[py1[7]], rvE, gUV, buD, cR, cG, cB)
		binary.LittleEndian.PutUint64(o0[24:32], uint64(p00)|uint64(p01)<<32)
		binary.LittleEndian.PutUint64(o1[24:32], uint64(p10)|uint64(p11)<<32)
	}
}

func writeUniformSpan8(y0, y1, us, vs, out0, out1 []byte, lut *yuvLUT, pct *premulClampTables) {
	yTab := &lut.y
	rvTab, guTab, gvTab, buTab := &lut.rv, &lut.gu, &lut.gv, &lut.bu
	cR, cG, cB := &pct.r, &pct.g, &pct.b
	n := len(y0)
	for col := 0; col+8 <= n; col += 8 {
		cc := col >> 1
		o := col << 2
		pus := us[cc : cc+4]
		pvs := vs[cc : cc+4]
		py0 := y0[col : col+8]
		py1 := y1[col : col+8]
		o0 := out0[o : o+32]
		o1 := out1[o : o+32]
		_ = pus[3]
		_ = pvs[3]
		_ = py0[7]
		_ = py1[7]
		_ = o0[31]
		_ = o1[31]

		u0, v0 := pus[0], pvs[0]
		rvE, gUV, buD := rvTab[v0], guTab[u0]+gvTab[v0], buTab[u0]
		p00 := packOpaqueLUT(yTab[py0[0]], rvE, gUV, buD, cR, cG, cB)
		p01 := packOpaqueLUT(yTab[py0[1]], rvE, gUV, buD, cR, cG, cB)
		p10 := packOpaqueLUT(yTab[py1[0]], rvE, gUV, buD, cR, cG, cB)
		p11 := packOpaqueLUT(yTab[py1[1]], rvE, gUV, buD, cR, cG, cB)
		binary.LittleEndian.PutUint64(o0[0:8], uint64(p00)|uint64(p01)<<32)
		binary.LittleEndian.PutUint64(o1[0:8], uint64(p10)|uint64(p11)<<32)

		u1, v1 := pus[1], pvs[1]
		rvE, gUV, buD = rvTab[v1], guTab[u1]+gvTab[v1], buTab[u1]
		p00 = packOpaqueLUT(yTab[py0[2]], rvE, gUV, buD, cR, cG, cB)
		p01 = packOpaqueLUT(yTab[py0[3]], rvE, gUV, buD, cR, cG, cB)
		p10 = packOpaqueLUT(yTab[py1[2]], rvE, gUV, buD, cR, cG, cB)
		p11 = packOpaqueLUT(yTab[py1[3]], rvE, gUV, buD, cR, cG, cB)
		binary.LittleEndian.PutUint64(o0[8:16], uint64(p00)|uint64(p01)<<32)
		binary.LittleEndian.PutUint64(o1[8:16], uint64(p10)|uint64(p11)<<32)

		u2, v2 := pus[2], pvs[2]
		rvE, gUV, buD = rvTab[v2], guTab[u2]+gvTab[v2], buTab[u2]
		p00 = packOpaqueLUT(yTab[py0[4]], rvE, gUV, buD, cR, cG, cB)
		p01 = packOpaqueLUT(yTab[py0[5]], rvE, gUV, buD, cR, cG, cB)
		p10 = packOpaqueLUT(yTab[py1[4]], rvE, gUV, buD, cR, cG, cB)
		p11 = packOpaqueLUT(yTab[py1[5]], rvE, gUV, buD, cR, cG, cB)
		binary.LittleEndian.PutUint64(o0[16:24], uint64(p00)|uint64(p01)<<32)
		binary.LittleEndian.PutUint64(o1[16:24], uint64(p10)|uint64(p11)<<32)

		u3, v3 := pus[3], pvs[3]
		rvE, gUV, buD = rvTab[v3], guTab[u3]+gvTab[v3], buTab[u3]
		p00 = packOpaqueLUT(yTab[py0[6]], rvE, gUV, buD, cR, cG, cB)
		p01 = packOpaqueLUT(yTab[py0[7]], rvE, gUV, buD, cR, cG, cB)
		p10 = packOpaqueLUT(yTab[py1[6]], rvE, gUV, buD, cR, cG, cB)
		p11 = packOpaqueLUT(yTab[py1[7]], rvE, gUV, buD, cR, cG, cB)
		binary.LittleEndian.PutUint64(o0[24:32], uint64(p00)|uint64(p01)<<32)
		binary.LittleEndian.PutUint64(o1[24:32], uint64(p10)|uint64(p11)<<32)
	}
}

func (p *yuvPlanes) toRGBAOpaque(dst *image.RGBA, lut *yuvLUT, w, h int) {
	cw := (w + 1) >> 1
	w8 := w &^ 7
	yTab := &lut.y
	rvTab, guTab, gvTab, buTab := &lut.rv, &lut.gu, &lut.gv, &lut.bu
	cR, cG, cB := &clampROpaque, &clampG, &clampB
	for row := 0; row+1 < h; row += 2 {
		y0 := p.y[row*p.yStride : row*p.yStride+w]
		y1 := p.y[(row+1)*p.yStride : (row+1)*p.yStride+w]
		urow := (row >> 1) * p.uStride
		vrow := (row >> 1) * p.vStride
		us := p.u[urow : urow+cw]
		vs := p.v[vrow : vrow+cw]
		out0 := dst.Pix[row*dst.Stride : row*dst.Stride+4*w]
		out1 := dst.Pix[(row+1)*dst.Stride : (row+1)*dst.Stride+4*w]
		if w8 > 0 {
			writeOpaqueSpan8(y0[:w8], y1[:w8], us[:w8>>1], vs[:w8>>1], out0[:w8<<2], out1[:w8<<2], lut)
		}
		col := w8
		for ; col+1 < w; col += 2 {
			cc := col >> 1
			u, v := us[cc], vs[cc]
			rvE, gUV, buD := rvTab[v], guTab[u]+gvTab[v], buTab[u]
			p00 := packOpaqueLUT(yTab[y0[col]], rvE, gUV, buD, cR, cG, cB)
			p01 := packOpaqueLUT(yTab[y0[col+1]], rvE, gUV, buD, cR, cG, cB)
			p10 := packOpaqueLUT(yTab[y1[col]], rvE, gUV, buD, cR, cG, cB)
			p11 := packOpaqueLUT(yTab[y1[col+1]], rvE, gUV, buD, cR, cG, cB)
			o := col << 2
			binary.LittleEndian.PutUint64(out0[o:], uint64(p00)|uint64(p01)<<32)
			binary.LittleEndian.PutUint64(out1[o:], uint64(p10)|uint64(p11)<<32)
		}
		if col < w {
			cc := col >> 1
			u, v := us[cc], vs[cc]
			rvE, gUV, buD := rvTab[v], guTab[u]+gvTab[v], buTab[u]
			o := col << 2
			binary.LittleEndian.PutUint32(out0[o:], packOpaqueLUT(yTab[y0[col]], rvE, gUV, buD, cR, cG, cB))
			binary.LittleEndian.PutUint32(out1[o:], packOpaqueLUT(yTab[y1[col]], rvE, gUV, buD, cR, cG, cB))
		}
	}
	if h&1 != 0 {
		row := h - 1
		y0 := p.y[row*p.yStride : row*p.yStride+w]
		urow := (row >> 1) * p.uStride
		vrow := (row >> 1) * p.vStride
		us := p.u[urow : urow+cw]
		vs := p.v[vrow : vrow+cw]
		out0 := dst.Pix[row*dst.Stride : row*dst.Stride+4*w]
		col := 0
		for ; col+1 < w; col += 2 {
			cc := col >> 1
			u, v := us[cc], vs[cc]
			rvE, gUV, buD := rvTab[v], guTab[u]+gvTab[v], buTab[u]
			p00 := packOpaqueLUT(yTab[y0[col]], rvE, gUV, buD, cR, cG, cB)
			p01 := packOpaqueLUT(yTab[y0[col+1]], rvE, gUV, buD, cR, cG, cB)
			binary.LittleEndian.PutUint64(out0[col<<2:], uint64(p00)|uint64(p01)<<32)
		}
		if col < w {
			cc := col >> 1
			u, v := us[cc], vs[cc]
			rvE, gUV, buD := rvTab[v], guTab[u]+gvTab[v], buTab[u]
			binary.LittleEndian.PutUint32(out0[col<<2:], packOpaqueLUT(yTab[y0[col]], rvE, gUV, buD, cR, cG, cB))
		}
	}
}

func (p *yuvPlanes) toRGBAAlpha(dst *image.RGBA, a *yuvPlanes, lut *yuvLUT, w, h int) {
	cw := (w + 1) >> 1
	yTab := &lut.y
	rvTab, guTab, gvTab, buTab := &lut.rv, &lut.gu, &lut.gv, &lut.bu
	ct := &clampTab
	cR, cG, cB := &clampROpaque, &clampG, &clampB
	var pct *premulClampTables
	for row := 0; row+1 < h; row += 2 {
		y0 := p.y[row*p.yStride : row*p.yStride+w]
		y1 := p.y[(row+1)*p.yStride : (row+1)*p.yStride+w]
		urow := (row >> 1) * p.uStride
		vrow := (row >> 1) * p.vStride
		us := p.u[urow : urow+cw]
		vs := p.v[vrow : vrow+cw]
		as0 := a.y[row*a.yStride : row*a.yStride+w]
		as1 := a.y[(row+1)*a.yStride : (row+1)*a.yStride+w]
		out0 := dst.Pix[row*dst.Stride : row*dst.Stride+4*w]
		out1 := dst.Pix[(row+1)*dst.Stride : (row+1)*dst.Stride+4*w]

		col := 0
		for col+1 < w {
			if col+8 <= w {
				a0 := binary.LittleEndian.Uint64(as0[col:])
				a1 := binary.LittleEndian.Uint64(as1[col:])
				if a0|a1 == 0 {
					start := col
					col += 8
					for col+32 <= w &&
						(binary.LittleEndian.Uint64(as0[col:])|binary.LittleEndian.Uint64(as1[col:])|
							binary.LittleEndian.Uint64(as0[col+8:])|binary.LittleEndian.Uint64(as1[col+8:])|
							binary.LittleEndian.Uint64(as0[col+16:])|binary.LittleEndian.Uint64(as1[col+16:])|
							binary.LittleEndian.Uint64(as0[col+24:])|binary.LittleEndian.Uint64(as1[col+24:])) == 0 {
						col += 32
					}
					for col+8 <= w && (binary.LittleEndian.Uint64(as0[col:])|binary.LittleEndian.Uint64(as1[col:])) == 0 {
						col += 8
					}
					clear(out0[start<<2 : col<<2])
					clear(out1[start<<2 : col<<2])
					continue
				}
				if a0&a1 == ^uint64(0) {
					start := col
					col += 8
					for col+32 <= w &&
						(binary.LittleEndian.Uint64(as0[col:])&binary.LittleEndian.Uint64(as1[col:])&
							binary.LittleEndian.Uint64(as0[col+8:])&binary.LittleEndian.Uint64(as1[col+8:])&
							binary.LittleEndian.Uint64(as0[col+16:])&binary.LittleEndian.Uint64(as1[col+16:])&
							binary.LittleEndian.Uint64(as0[col+24:])&binary.LittleEndian.Uint64(as1[col+24:])) == ^uint64(0) {
						col += 32
					}
					for col+8 <= w && (binary.LittleEndian.Uint64(as0[col:])&binary.LittleEndian.Uint64(as1[col:])) == ^uint64(0) {
						col += 8
					}
					writeOpaqueSpan8(y0[start:col], y1[start:col], us[start>>1:col>>1], vs[start>>1:col>>1], out0[start<<2:col<<2], out1[start<<2:col<<2], lut)
					continue
				}
				alphaByte := byte(a0)
				alphaWord := uniformAlphaWord[alphaByte]
				if a0 == alphaWord && a1 == alphaWord {
					if pct == nil || pct.alpha != alphaByte {
						pct = getPremulClampTables(alphaByte)
					}
					start := col
					col += 8
					for col+8 <= w && binary.LittleEndian.Uint64(as0[col:]) == alphaWord && binary.LittleEndian.Uint64(as1[col:]) == alphaWord {
						col += 8
					}
					writeUniformSpan8(y0[start:col], y1[start:col], us[start>>1:col>>1], vs[start>>1:col>>1], out0[start<<2:col<<2], out1[start<<2:col<<2], lut, pct)
					continue
				}
			}
			a00, a01 := as0[col], as0[col+1]
			a10, a11 := as1[col], as1[col+1]
			o := col << 2
			if a00|a01|a10|a11 == 0 {
				binary.LittleEndian.PutUint64(out0[o:], 0)
				binary.LittleEndian.PutUint64(out1[o:], 0)
				col += 2
				continue
			}
			cc := col >> 1
			u, v := us[cc], vs[cc]
			rvE, gUV, buD := rvTab[v], guTab[u]+gvTab[v], buTab[u]
			if a00&a01&a10&a11 == 255 {
				p00 := packOpaqueLUT(yTab[y0[col]], rvE, gUV, buD, cR, cG, cB)
				p01 := packOpaqueLUT(yTab[y0[col+1]], rvE, gUV, buD, cR, cG, cB)
				p10 := packOpaqueLUT(yTab[y1[col]], rvE, gUV, buD, cR, cG, cB)
				p11 := packOpaqueLUT(yTab[y1[col+1]], rvE, gUV, buD, cR, cG, cB)
				binary.LittleEndian.PutUint64(out0[o:], uint64(p00)|uint64(p01)<<32)
				binary.LittleEndian.PutUint64(out1[o:], uint64(p10)|uint64(p11)<<32)
				col += 2
				continue
			}
			var p00, p01, p10, p11 uint32
			if a00 != 0 {
				p00 = packPremulLUT(yTab[y0[col]], rvE, gUV, buD, a00, ct)
			}
			if a01 != 0 {
				p01 = packPremulLUT(yTab[y0[col+1]], rvE, gUV, buD, a01, ct)
			}
			if a10 != 0 {
				p10 = packPremulLUT(yTab[y1[col]], rvE, gUV, buD, a10, ct)
			}
			if a11 != 0 {
				p11 = packPremulLUT(yTab[y1[col+1]], rvE, gUV, buD, a11, ct)
			}
			binary.LittleEndian.PutUint64(out0[o:], uint64(p00)|uint64(p01)<<32)
			binary.LittleEndian.PutUint64(out1[o:], uint64(p10)|uint64(p11)<<32)
			col += 2
		}
		if col < w {
			a00, a10 := as0[col], as1[col]
			o := col << 2
			if a00|a10 == 0 {
				binary.LittleEndian.PutUint32(out0[o:], 0)
				binary.LittleEndian.PutUint32(out1[o:], 0)
			} else {
				cc := col >> 1
				u, v := us[cc], vs[cc]
				rvE, gUV, buD := rvTab[v], guTab[u]+gvTab[v], buTab[u]
				var p00, p10 uint32
				if a00 != 0 {
					p00 = packPremulLUT(yTab[y0[col]], rvE, gUV, buD, a00, ct)
				}
				if a10 != 0 {
					p10 = packPremulLUT(yTab[y1[col]], rvE, gUV, buD, a10, ct)
				}
				binary.LittleEndian.PutUint32(out0[o:], p00)
				binary.LittleEndian.PutUint32(out1[o:], p10)
			}
		}
	}
	if h&1 != 0 {
		row := h - 1
		y0 := p.y[row*p.yStride : row*p.yStride+w]
		urow := (row >> 1) * p.uStride
		vrow := (row >> 1) * p.vStride
		us := p.u[urow : urow+cw]
		vs := p.v[vrow : vrow+cw]
		as0 := a.y[row*a.yStride : row*a.yStride+w]
		out0 := dst.Pix[row*dst.Stride : row*dst.Stride+4*w]
		col := 0
		for ; col+1 < w; col += 2 {
			a00, a01 := as0[col], as0[col+1]
			o := col << 2
			if a00|a01 == 0 {
				binary.LittleEndian.PutUint64(out0[o:], 0)
				continue
			}
			cc := col >> 1
			u, v := us[cc], vs[cc]
			rvE, gUV, buD := rvTab[v], guTab[u]+gvTab[v], buTab[u]
			var p00, p01 uint32
			if a00 != 0 {
				p00 = packPremulLUT(yTab[y0[col]], rvE, gUV, buD, a00, ct)
			}
			if a01 != 0 {
				p01 = packPremulLUT(yTab[y0[col+1]], rvE, gUV, buD, a01, ct)
			}
			binary.LittleEndian.PutUint64(out0[o:], uint64(p00)|uint64(p01)<<32)
		}
		if col < w {
			a00 := as0[col]
			o := col << 2
			if a00 == 0 {
				binary.LittleEndian.PutUint32(out0[o:], 0)
			} else {
				cc := col >> 1
				u, v := us[cc], vs[cc]
				rvE, gUV, buD := rvTab[v], guTab[u]+gvTab[v], buTab[u]
				binary.LittleEndian.PutUint32(out0[o:], packPremulLUT(yTab[y0[col]], rvE, gUV, buD, a00, ct))
			}
		}
	}
}

func packOpaqueLUT(c, rvE, gUV, buD uint32, cR, cG, cB *[1024]uint32) uint32 {
	return cR[(c+rvE)>>yuvIndexShift] | cG[(c+gUV)>>yuvIndexShift] | cB[(c+buD)>>yuvIndexShift]
}

func packPremulLUT(c, rvE, gUV, buD uint32, alpha uint8, ct *[1024]uint8) uint32 {
	r := uint32(ct[(c+rvE)>>yuvIndexShift])
	g := uint32(ct[(c+gUV)>>yuvIndexShift])
	b := uint32(ct[(c+buD)>>yuvIndexShift])
	a := uint32(alpha)
	tr := r*a + 128
	tg := g*a + 128
	tb := b*a + 128
	return ((tr + tr>>8) >> 8) | (((tg + tg>>8) >> 8) << 8) | (((tb + tb>>8) >> 8) << 16) | a<<24
}

func packPremul(r, g, b, alpha uint8) uint32 {
	if alpha == 0 {
		return 0
	}
	a := uint32(alpha)
	tr := uint32(r)*a + 128
	tg := uint32(g)*a + 128
	tb := uint32(b)*a + 128
	return ((tr + tr>>8) >> 8) | (((tg + tg>>8) >> 8) << 8) | (((tb + tb>>8) >> 8) << 16) | a<<24
}

func clamp8(v int32) uint8 { return uint8(min(max(v, 0), 255)) }
