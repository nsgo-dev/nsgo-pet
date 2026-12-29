package pet

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"slices"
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

// yuvLUT holds precomputed 8.8 fixed-point YUV-to-RGB tables for one color
// matrix/range. y[v] folds the black-level offset, +128 rounding, and
// +clampOffset<<8 bias so (y[Y] + chroma) >> 8 is always in [0, 1023].
type yuvLUT struct {
	y  [256]int32
	rv [256]int32
	gu [256]int32
	gv [256]int32
	bu [256]int32
}

const clampOffset = 384

var (
	bt601LimitedLUT yuvLUT
	bt709LimitedLUT yuvLUT
	bt601FullLUT    yuvLUT
	bt709FullLUT    yuvLUT
	clampTab        [1024]uint8
	// uniformAlphaWord[a] holds 8 copies of byte a in little-endian order.
	uniformAlphaWord [256]uint64
)

// premulTab[a][v] = round(v*a / 255) for all 8-bit values v and alpha a.
var premulTab [256][256]uint8

func buildYUVLUT(m yuvMatrix, black int32) yuvLUT {
	var l yuvLUT
	bias := 128 - m.y*black + clampOffset<<8
	for i := range int32(256) {
		l.y[i] = m.y*i + bias
		c := i - 128
		l.rv[i] = m.rv * c
		l.gu[i] = -m.gu * c
		l.gv[i] = -m.gv * c
		l.bu[i] = m.bu * c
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
		if v < 0 {
			clampTab[i] = 0
		} else if v > 255 {
			clampTab[i] = 255
		} else {
			clampTab[i] = uint8(v)
		}
	}
	for a := range 256 {
		var b [8]byte
		for k := range b {
			b[k] = byte(a)
		}
		uniformAlphaWord[a] = binary.LittleEndian.Uint64(b[:])
	}
	for a := 1; a < 256; a++ {
		for v := range 256 {
			premulTab[a][v] = uint8((v*a + 127) / 255)
		}
	}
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

func (p *yuvPlanes) toRGBAOpaque(dst *image.RGBA, lut *yuvLUT, w, h int) {
	cw := (w + 1) >> 1
	yTab := &lut.y
	rvTab, guTab, gvTab, buTab := &lut.rv, &lut.gu, &lut.gv, &lut.bu
	ct := &clampTab
	for row := 0; row+1 < h; row += 2 {
		y0 := p.y[row*p.yStride : row*p.yStride+w]
		y1 := p.y[(row+1)*p.yStride : (row+1)*p.yStride+w]
		urow := (row >> 1) * p.uStride
		vrow := (row >> 1) * p.vStride
		us := p.u[urow : urow+cw]
		vs := p.v[vrow : vrow+cw]
		out0 := dst.Pix[row*dst.Stride : row*dst.Stride+4*w]
		out1 := dst.Pix[(row+1)*dst.Stride : (row+1)*dst.Stride+4*w]
		col := 0
		for ; col+8 <= w; col += 8 {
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
			p00 := packOpaqueLUT(yTab[py0[0]], rvE, gUV, buD, ct)
			p01 := packOpaqueLUT(yTab[py0[1]], rvE, gUV, buD, ct)
			p10 := packOpaqueLUT(yTab[py1[0]], rvE, gUV, buD, ct)
			p11 := packOpaqueLUT(yTab[py1[1]], rvE, gUV, buD, ct)
			binary.LittleEndian.PutUint64(o0[0:8], uint64(p00)|uint64(p01)<<32)
			binary.LittleEndian.PutUint64(o1[0:8], uint64(p10)|uint64(p11)<<32)

			u1, v1 := pus[1], pvs[1]
			rvE, gUV, buD = rvTab[v1], guTab[u1]+gvTab[v1], buTab[u1]
			p00 = packOpaqueLUT(yTab[py0[2]], rvE, gUV, buD, ct)
			p01 = packOpaqueLUT(yTab[py0[3]], rvE, gUV, buD, ct)
			p10 = packOpaqueLUT(yTab[py1[2]], rvE, gUV, buD, ct)
			p11 = packOpaqueLUT(yTab[py1[3]], rvE, gUV, buD, ct)
			binary.LittleEndian.PutUint64(o0[8:16], uint64(p00)|uint64(p01)<<32)
			binary.LittleEndian.PutUint64(o1[8:16], uint64(p10)|uint64(p11)<<32)

			u2, v2 := pus[2], pvs[2]
			rvE, gUV, buD = rvTab[v2], guTab[u2]+gvTab[v2], buTab[u2]
			p00 = packOpaqueLUT(yTab[py0[4]], rvE, gUV, buD, ct)
			p01 = packOpaqueLUT(yTab[py0[5]], rvE, gUV, buD, ct)
			p10 = packOpaqueLUT(yTab[py1[4]], rvE, gUV, buD, ct)
			p11 = packOpaqueLUT(yTab[py1[5]], rvE, gUV, buD, ct)
			binary.LittleEndian.PutUint64(o0[16:24], uint64(p00)|uint64(p01)<<32)
			binary.LittleEndian.PutUint64(o1[16:24], uint64(p10)|uint64(p11)<<32)

			u3, v3 := pus[3], pvs[3]
			rvE, gUV, buD = rvTab[v3], guTab[u3]+gvTab[v3], buTab[u3]
			p00 = packOpaqueLUT(yTab[py0[6]], rvE, gUV, buD, ct)
			p01 = packOpaqueLUT(yTab[py0[7]], rvE, gUV, buD, ct)
			p10 = packOpaqueLUT(yTab[py1[6]], rvE, gUV, buD, ct)
			p11 = packOpaqueLUT(yTab[py1[7]], rvE, gUV, buD, ct)
			binary.LittleEndian.PutUint64(o0[24:32], uint64(p00)|uint64(p01)<<32)
			binary.LittleEndian.PutUint64(o1[24:32], uint64(p10)|uint64(p11)<<32)
		}
		for ; col+1 < w; col += 2 {
			cc := col >> 1
			u, v := us[cc], vs[cc]
			rvE, gUV, buD := rvTab[v], guTab[u]+gvTab[v], buTab[u]
			p00 := packOpaqueLUT(yTab[y0[col]], rvE, gUV, buD, ct)
			p01 := packOpaqueLUT(yTab[y0[col+1]], rvE, gUV, buD, ct)
			p10 := packOpaqueLUT(yTab[y1[col]], rvE, gUV, buD, ct)
			p11 := packOpaqueLUT(yTab[y1[col+1]], rvE, gUV, buD, ct)
			o := col << 2
			binary.LittleEndian.PutUint64(out0[o:], uint64(p00)|uint64(p01)<<32)
			binary.LittleEndian.PutUint64(out1[o:], uint64(p10)|uint64(p11)<<32)
		}
		if col < w {
			cc := col >> 1
			u, v := us[cc], vs[cc]
			rvE, gUV, buD := rvTab[v], guTab[u]+gvTab[v], buTab[u]
			o := col << 2
			binary.LittleEndian.PutUint32(out0[o:], packOpaqueLUT(yTab[y0[col]], rvE, gUV, buD, ct))
			binary.LittleEndian.PutUint32(out1[o:], packOpaqueLUT(yTab[y1[col]], rvE, gUV, buD, ct))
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
			p00 := packOpaqueLUT(yTab[y0[col]], rvE, gUV, buD, ct)
			p01 := packOpaqueLUT(yTab[y0[col+1]], rvE, gUV, buD, ct)
			binary.LittleEndian.PutUint64(out0[col<<2:], uint64(p00)|uint64(p01)<<32)
		}
		if col < w {
			cc := col >> 1
			u, v := us[cc], vs[cc]
			rvE, gUV, buD := rvTab[v], guTab[u]+gvTab[v], buTab[u]
			binary.LittleEndian.PutUint32(out0[col<<2:], packOpaqueLUT(yTab[y0[col]], rvE, gUV, buD, ct))
		}
	}
}

func (p *yuvPlanes) toRGBAAlpha(dst *image.RGBA, a *yuvPlanes, lut *yuvLUT, w, h int) {
	cw := (w + 1) >> 1
	yTab := &lut.y
	rvTab, guTab, gvTab, buTab := &lut.rv, &lut.gu, &lut.gv, &lut.bu
	ct := &clampTab
	var (
		pClamp      [1024]uint8
		pClampAlpha uint8
		pClampReady bool
	)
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
					for col+8 <= w && (binary.LittleEndian.Uint64(as0[col:])|binary.LittleEndian.Uint64(as1[col:])) == 0 {
						col += 8
					}
					clear(out0[start<<2 : col<<2])
					clear(out1[start<<2 : col<<2])
					continue
				}
				if a0&a1 == ^uint64(0) {
					for {
						o := col << 2
						cc := col >> 1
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
						p00 := packOpaqueLUT(yTab[py0[0]], rvE, gUV, buD, ct)
						p01 := packOpaqueLUT(yTab[py0[1]], rvE, gUV, buD, ct)
						p10 := packOpaqueLUT(yTab[py1[0]], rvE, gUV, buD, ct)
						p11 := packOpaqueLUT(yTab[py1[1]], rvE, gUV, buD, ct)
						binary.LittleEndian.PutUint64(o0[0:8], uint64(p00)|uint64(p01)<<32)
						binary.LittleEndian.PutUint64(o1[0:8], uint64(p10)|uint64(p11)<<32)

						u1, v1 := pus[1], pvs[1]
						rvE, gUV, buD = rvTab[v1], guTab[u1]+gvTab[v1], buTab[u1]
						p00 = packOpaqueLUT(yTab[py0[2]], rvE, gUV, buD, ct)
						p01 = packOpaqueLUT(yTab[py0[3]], rvE, gUV, buD, ct)
						p10 = packOpaqueLUT(yTab[py1[2]], rvE, gUV, buD, ct)
						p11 = packOpaqueLUT(yTab[py1[3]], rvE, gUV, buD, ct)
						binary.LittleEndian.PutUint64(o0[8:16], uint64(p00)|uint64(p01)<<32)
						binary.LittleEndian.PutUint64(o1[8:16], uint64(p10)|uint64(p11)<<32)

						u2, v2 := pus[2], pvs[2]
						rvE, gUV, buD = rvTab[v2], guTab[u2]+gvTab[v2], buTab[u2]
						p00 = packOpaqueLUT(yTab[py0[4]], rvE, gUV, buD, ct)
						p01 = packOpaqueLUT(yTab[py0[5]], rvE, gUV, buD, ct)
						p10 = packOpaqueLUT(yTab[py1[4]], rvE, gUV, buD, ct)
						p11 = packOpaqueLUT(yTab[py1[5]], rvE, gUV, buD, ct)
						binary.LittleEndian.PutUint64(o0[16:24], uint64(p00)|uint64(p01)<<32)
						binary.LittleEndian.PutUint64(o1[16:24], uint64(p10)|uint64(p11)<<32)

						u3, v3 := pus[3], pvs[3]
						rvE, gUV, buD = rvTab[v3], guTab[u3]+gvTab[v3], buTab[u3]
						p00 = packOpaqueLUT(yTab[py0[6]], rvE, gUV, buD, ct)
						p01 = packOpaqueLUT(yTab[py0[7]], rvE, gUV, buD, ct)
						p10 = packOpaqueLUT(yTab[py1[6]], rvE, gUV, buD, ct)
						p11 = packOpaqueLUT(yTab[py1[7]], rvE, gUV, buD, ct)
						binary.LittleEndian.PutUint64(o0[24:32], uint64(p00)|uint64(p01)<<32)
						binary.LittleEndian.PutUint64(o1[24:32], uint64(p10)|uint64(p11)<<32)

						col += 8
						if col+8 > w || (binary.LittleEndian.Uint64(as0[col:])&binary.LittleEndian.Uint64(as1[col:])) != ^uint64(0) {
							break
						}
					}
					continue
				}
				alphaByte := byte(a0)
				alphaWord := uniformAlphaWord[alphaByte]
				if a0 == alphaWord && a1 == alphaWord {
					if !pClampReady || pClampAlpha != alphaByte {
						clear(pClamp[:clampOffset])
						copy(pClamp[clampOffset:clampOffset+256], premulTab[alphaByte][:])
						for i := clampOffset + 256; i < len(pClamp); i++ {
							pClamp[i] = alphaByte
						}
						pClampAlpha = alphaByte
						pClampReady = true
					}
					aShift := uint32(alphaByte) << 24
					pct := &pClamp
					for {
						o := col << 2
						cc := col >> 1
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
						p00 := packPremulClampLUT(yTab[py0[0]], rvE, gUV, buD, pct, aShift)
						p01 := packPremulClampLUT(yTab[py0[1]], rvE, gUV, buD, pct, aShift)
						p10 := packPremulClampLUT(yTab[py1[0]], rvE, gUV, buD, pct, aShift)
						p11 := packPremulClampLUT(yTab[py1[1]], rvE, gUV, buD, pct, aShift)
						binary.LittleEndian.PutUint64(o0[0:8], uint64(p00)|uint64(p01)<<32)
						binary.LittleEndian.PutUint64(o1[0:8], uint64(p10)|uint64(p11)<<32)

						u1, v1 := pus[1], pvs[1]
						rvE, gUV, buD = rvTab[v1], guTab[u1]+gvTab[v1], buTab[u1]
						p00 = packPremulClampLUT(yTab[py0[2]], rvE, gUV, buD, pct, aShift)
						p01 = packPremulClampLUT(yTab[py0[3]], rvE, gUV, buD, pct, aShift)
						p10 = packPremulClampLUT(yTab[py1[2]], rvE, gUV, buD, pct, aShift)
						p11 = packPremulClampLUT(yTab[py1[3]], rvE, gUV, buD, pct, aShift)
						binary.LittleEndian.PutUint64(o0[8:16], uint64(p00)|uint64(p01)<<32)
						binary.LittleEndian.PutUint64(o1[8:16], uint64(p10)|uint64(p11)<<32)

						u2, v2 := pus[2], pvs[2]
						rvE, gUV, buD = rvTab[v2], guTab[u2]+gvTab[v2], buTab[u2]
						p00 = packPremulClampLUT(yTab[py0[4]], rvE, gUV, buD, pct, aShift)
						p01 = packPremulClampLUT(yTab[py0[5]], rvE, gUV, buD, pct, aShift)
						p10 = packPremulClampLUT(yTab[py1[4]], rvE, gUV, buD, pct, aShift)
						p11 = packPremulClampLUT(yTab[py1[5]], rvE, gUV, buD, pct, aShift)
						binary.LittleEndian.PutUint64(o0[16:24], uint64(p00)|uint64(p01)<<32)
						binary.LittleEndian.PutUint64(o1[16:24], uint64(p10)|uint64(p11)<<32)

						u3, v3 := pus[3], pvs[3]
						rvE, gUV, buD = rvTab[v3], guTab[u3]+gvTab[v3], buTab[u3]
						p00 = packPremulClampLUT(yTab[py0[6]], rvE, gUV, buD, pct, aShift)
						p01 = packPremulClampLUT(yTab[py0[7]], rvE, gUV, buD, pct, aShift)
						p10 = packPremulClampLUT(yTab[py1[6]], rvE, gUV, buD, pct, aShift)
						p11 = packPremulClampLUT(yTab[py1[7]], rvE, gUV, buD, pct, aShift)
						binary.LittleEndian.PutUint64(o0[24:32], uint64(p00)|uint64(p01)<<32)
						binary.LittleEndian.PutUint64(o1[24:32], uint64(p10)|uint64(p11)<<32)

						col += 8
						if col+8 > w || binary.LittleEndian.Uint64(as0[col:]) != alphaWord || binary.LittleEndian.Uint64(as1[col:]) != alphaWord {
							break
						}
					}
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
				p00 := packOpaqueLUT(yTab[y0[col]], rvE, gUV, buD, ct)
				p01 := packOpaqueLUT(yTab[y0[col+1]], rvE, gUV, buD, ct)
				p10 := packOpaqueLUT(yTab[y1[col]], rvE, gUV, buD, ct)
				p11 := packOpaqueLUT(yTab[y1[col+1]], rvE, gUV, buD, ct)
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

func packOpaqueLUT(c, rvE, gUV, buD int32, ct *[1024]uint8) uint32 {
	r := ct[((c+rvE)>>8)&1023]
	g := ct[((c+gUV)>>8)&1023]
	b := ct[((c+buD)>>8)&1023]
	return uint32(r) | uint32(g)<<8 | uint32(b)<<16 | 0xff000000
}

func packPremulClampLUT(c, rvE, gUV, buD int32, pct *[1024]uint8, aShift uint32) uint32 {
	r := pct[((c+rvE)>>8)&1023]
	g := pct[((c+gUV)>>8)&1023]
	b := pct[((c+buD)>>8)&1023]
	return uint32(r) | uint32(g)<<8 | uint32(b)<<16 | aShift
}

func packPremulLUT(c, rvE, gUV, buD int32, alpha uint8, ct *[1024]uint8) uint32 {
	r := ct[((c+rvE)>>8)&1023]
	g := ct[((c+gUV)>>8)&1023]
	b := ct[((c+buD)>>8)&1023]
	pt := &premulTab[alpha]
	return uint32(pt[r]) | uint32(pt[g])<<8 | uint32(pt[b])<<16 | uint32(alpha)<<24
}

func packPremul(r, g, b, alpha uint8) uint32 {
	pt := &premulTab[alpha]
	return uint32(pt[r]) | uint32(pt[g])<<8 | uint32(pt[b])<<16 | uint32(alpha)<<24
}

func clamp8(v int32) uint8 { return uint8(min(max(v, 0), 255)) }
