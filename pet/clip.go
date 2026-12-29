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

// premulTab[a][v] = round(v*a / 255) for all 8-bit values v and alpha a.
var premulTab [256][256]uint8

func init() {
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
	// Fold rounding (+128) and black-level offset (-m.y*black) into the per-2x2 chroma offsets.
	bias := 128 - m.y*black
	if a == nil {
		p.toRGBAOpaque(dst, m, bias, w, h)
		return
	}
	p.toRGBAAlpha(dst, a, m, bias, w, h)
}

func (p *yuvPlanes) toRGBAOpaque(dst *image.RGBA, m yuvMatrix, bias int32, w, h int) {
	cw := (w + 1) >> 1
	pairs := w >> 1
	yScale, rv, gu, gv, bu := m.y, m.rv, m.gu, m.gv, m.bu
	for row := 0; row+1 < h; row += 2 {
		y0 := p.y[row*p.yStride : row*p.yStride+w]
		y1 := p.y[(row+1)*p.yStride : (row+1)*p.yStride+w]
		urow := (row >> 1) * p.uStride
		vrow := (row >> 1) * p.vStride
		us := p.u[urow : urow+cw]
		vs := p.v[vrow : vrow+cw]
		out0 := dst.Pix[row*dst.Stride : row*dst.Stride+4*w]
		out1 := dst.Pix[(row+1)*dst.Stride : (row+1)*dst.Stride+4*w]
		if pairs > 0 {
			py0 := y0[:pairs*2]
			py1 := y1[:pairs*2]
			pus := us[:pairs]
			pvs := vs[:pairs]
			po0 := out0[:pairs*8]
			po1 := out1[:pairs*8]
			for cc := range pairs {
				d := int32(pus[cc]) - 128
				e := int32(pvs[cc]) - 128
				rvE := rv*e + bias
				gUV := -gu*d - gv*e + bias
				buD := bu*d + bias
				col := cc * 2
				p00 := packOpaquePixel(int32(py0[col]), yScale, rvE, gUV, buD)
				p01 := packOpaquePixel(int32(py0[col+1]), yScale, rvE, gUV, buD)
				p10 := packOpaquePixel(int32(py1[col]), yScale, rvE, gUV, buD)
				p11 := packOpaquePixel(int32(py1[col+1]), yScale, rvE, gUV, buD)
				o := cc * 8
				binary.LittleEndian.PutUint64(po0[o:], uint64(p00)|uint64(p01)<<32)
				binary.LittleEndian.PutUint64(po1[o:], uint64(p10)|uint64(p11)<<32)
			}
		}
		if w&1 != 0 {
			col := w - 1
			cc := col >> 1
			d := int32(us[cc]) - 128
			e := int32(vs[cc]) - 128
			rvE := rv*e + bias
			gUV := -gu*d - gv*e + bias
			buD := bu*d + bias
			o := col << 2
			binary.LittleEndian.PutUint32(out0[o:], packOpaquePixel(int32(y0[col]), yScale, rvE, gUV, buD))
			binary.LittleEndian.PutUint32(out1[o:], packOpaquePixel(int32(y1[col]), yScale, rvE, gUV, buD))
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
		if pairs > 0 {
			py0 := y0[:pairs*2]
			pus := us[:pairs]
			pvs := vs[:pairs]
			po0 := out0[:pairs*8]
			for cc := range pairs {
				d := int32(pus[cc]) - 128
				e := int32(pvs[cc]) - 128
				rvE := rv*e + bias
				gUV := -gu*d - gv*e + bias
				buD := bu*d + bias
				col := cc * 2
				p00 := packOpaquePixel(int32(py0[col]), yScale, rvE, gUV, buD)
				p01 := packOpaquePixel(int32(py0[col+1]), yScale, rvE, gUV, buD)
				binary.LittleEndian.PutUint64(po0[cc*8:], uint64(p00)|uint64(p01)<<32)
			}
		}
		if w&1 != 0 {
			col := w - 1
			cc := col >> 1
			d := int32(us[cc]) - 128
			e := int32(vs[cc]) - 128
			rvE := rv*e + bias
			gUV := -gu*d - gv*e + bias
			buD := bu*d + bias
			binary.LittleEndian.PutUint32(out0[col<<2:], packOpaquePixel(int32(y0[col]), yScale, rvE, gUV, buD))
		}
	}
}

func (p *yuvPlanes) toRGBAAlpha(dst *image.RGBA, a *yuvPlanes, m yuvMatrix, bias int32, w, h int) {
	cw := (w + 1) >> 1
	yScale, rv, gu, gv, bu := m.y, m.rv, m.gu, m.gv, m.bu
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
			if col&7 == 0 && col+8 <= w {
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
						for k := range 4 {
							d := int32(pus[k]) - 128
							e := int32(pvs[k]) - 128
							rvE := rv*e + bias
							gUV := -gu*d - gv*e + bias
							buD := bu*d + bias
							c2 := k * 2
							p00 := packOpaquePixel(int32(py0[c2]), yScale, rvE, gUV, buD)
							p01 := packOpaquePixel(int32(py0[c2+1]), yScale, rvE, gUV, buD)
							p10 := packOpaquePixel(int32(py1[c2]), yScale, rvE, gUV, buD)
							p11 := packOpaquePixel(int32(py1[c2+1]), yScale, rvE, gUV, buD)
							ok := k * 8
							binary.LittleEndian.PutUint64(o0[ok:], uint64(p00)|uint64(p01)<<32)
							binary.LittleEndian.PutUint64(o1[ok:], uint64(p10)|uint64(p11)<<32)
						}
						col += 8
						if col+8 > w || (binary.LittleEndian.Uint64(as0[col:])&binary.LittleEndian.Uint64(as1[col:])) != ^uint64(0) {
							break
						}
					}
					continue
				}
				alphaByte := byte(a0)
				alphaWord := uint64(alphaByte) * 0x0101010101010101
				if a0 == alphaWord && a1 == alphaWord {
					pt := &premulTab[alphaByte]
					aShift := uint32(alphaByte) << 24
					for {
						o := col << 2
						cc := col >> 1
						pus := us[cc : cc+4]
						pvs := vs[cc : cc+4]
						py0 := y0[col : col+8]
						py1 := y1[col : col+8]
						o0 := out0[o : o+32]
						o1 := out1[o : o+32]
						for k := range 4 {
							d := int32(pus[k]) - 128
							e := int32(pvs[k]) - 128
							rvE := rv*e + bias
							gUV := -gu*d - gv*e + bias
							buD := bu*d + bias
							c2 := k * 2
							p00 := packPremulWithTab(int32(py0[c2]), yScale, rvE, gUV, buD, pt, aShift)
							p01 := packPremulWithTab(int32(py0[c2+1]), yScale, rvE, gUV, buD, pt, aShift)
							p10 := packPremulWithTab(int32(py1[c2]), yScale, rvE, gUV, buD, pt, aShift)
							p11 := packPremulWithTab(int32(py1[c2+1]), yScale, rvE, gUV, buD, pt, aShift)
							ok := k * 8
							binary.LittleEndian.PutUint64(o0[ok:], uint64(p00)|uint64(p01)<<32)
							binary.LittleEndian.PutUint64(o1[ok:], uint64(p10)|uint64(p11)<<32)
						}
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
			d := int32(us[cc]) - 128
			e := int32(vs[cc]) - 128
			rvE := rv*e + bias
			gUV := -gu*d - gv*e + bias
			buD := bu*d + bias
			if a00&a01&a10&a11 == 255 {
				p00 := packOpaquePixel(int32(y0[col]), yScale, rvE, gUV, buD)
				p01 := packOpaquePixel(int32(y0[col+1]), yScale, rvE, gUV, buD)
				p10 := packOpaquePixel(int32(y1[col]), yScale, rvE, gUV, buD)
				p11 := packOpaquePixel(int32(y1[col+1]), yScale, rvE, gUV, buD)
				binary.LittleEndian.PutUint64(out0[o:], uint64(p00)|uint64(p01)<<32)
				binary.LittleEndian.PutUint64(out1[o:], uint64(p10)|uint64(p11)<<32)
				col += 2
				continue
			}
			var p00, p01, p10, p11 uint32
			if a00 != 0 {
				p00 = packPremulYUV(int32(y0[col]), yScale, rvE, gUV, buD, a00)
			}
			if a01 != 0 {
				p01 = packPremulYUV(int32(y0[col+1]), yScale, rvE, gUV, buD, a01)
			}
			if a10 != 0 {
				p10 = packPremulYUV(int32(y1[col]), yScale, rvE, gUV, buD, a10)
			}
			if a11 != 0 {
				p11 = packPremulYUV(int32(y1[col+1]), yScale, rvE, gUV, buD, a11)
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
				d := int32(us[cc]) - 128
				e := int32(vs[cc]) - 128
				rvE := rv*e + bias
				gUV := -gu*d - gv*e + bias
				buD := bu*d + bias
				var p00, p10 uint32
				if a00 != 0 {
					p00 = packPremulYUV(int32(y0[col]), yScale, rvE, gUV, buD, a00)
				}
				if a10 != 0 {
					p10 = packPremulYUV(int32(y1[col]), yScale, rvE, gUV, buD, a10)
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
			d := int32(us[cc]) - 128
			e := int32(vs[cc]) - 128
			rvE := rv*e + bias
			gUV := -gu*d - gv*e + bias
			buD := bu*d + bias
			var p00, p01 uint32
			if a00 != 0 {
				p00 = packPremulYUV(int32(y0[col]), yScale, rvE, gUV, buD, a00)
			}
			if a01 != 0 {
				p01 = packPremulYUV(int32(y0[col+1]), yScale, rvE, gUV, buD, a01)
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
				d := int32(us[cc]) - 128
				e := int32(vs[cc]) - 128
				rvE := rv*e + bias
				gUV := -gu*d - gv*e + bias
				buD := bu*d + bias
				binary.LittleEndian.PutUint32(out0[o:], packPremulYUV(int32(y0[col]), yScale, rvE, gUV, buD, a00))
			}
		}
	}
}

func packOpaquePixel(y, yScale, rvE, gUV, buD int32) uint32 {
	c := yScale * y
	r := clamp8((c + rvE) >> 8)
	g := clamp8((c + gUV) >> 8)
	b := clamp8((c + buD) >> 8)
	return uint32(r) | uint32(g)<<8 | uint32(b)<<16 | 0xff000000
}

func packPremulWithTab(y, yScale, rvE, gUV, buD int32, pt *[256]uint8, aShift uint32) uint32 {
	c := yScale * y
	r := clamp8((c + rvE) >> 8)
	g := clamp8((c + gUV) >> 8)
	b := clamp8((c + buD) >> 8)
	return uint32(pt[r]) | uint32(pt[g])<<8 | uint32(pt[b])<<16 | aShift
}

func packPremulYUV(y, yScale, rvE, gUV, buD int32, alpha uint8) uint32 {
	return packPremulWithTab(y, yScale, rvE, gUV, buD, &premulTab[alpha], uint32(alpha)<<24)
}

func packPremul(r, g, b, alpha uint8) uint32 {
	pt := &premulTab[alpha]
	return uint32(pt[r]) | uint32(pt[g])<<8 | uint32(pt[b])<<16 | uint32(alpha)<<24
}

func clamp8(v int32) uint8 { return uint8(min(max(v, 0), 255)) }
