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

// webmFile is what demuxClip reads of a WebM file. A video frame with alpha is a BlockGroup, as only a BlockGroup has additions; one without may be a SimpleBlock.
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

// trackVideo is Matroska's TrackType of a video track.
const trackVideo = 1

// alphaAddID is the BlockAddID of the additions that hold a frame's alpha picture, as Matroska's AlphaMode 1 says. It is also BlockAddID's default, which a muxer may leave out; ebml-go fills in no defaults, so an absent BlockAddID reads as 0, which no BlockMore may have.
const alphaAddID = 1

// demuxClip reads the VP9 video track of a WebM file.
func demuxClip(data []byte) (*clip, error) {
	var f webmFile
	if err := ebml.Unmarshal(bytes.NewReader(data), &f, ebml.WithIgnoreUnknown(true)); err != nil {
		return nil, err
	}
	s := &f.Segment
	scale := s.Info.TimecodeScale
	if scale == 0 {
		// Matroska's default: timecodes in milliseconds.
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
	// A cluster's SimpleBlocks and BlockGroups come apart above; VP9 in WebM decodes in the order frames show, as its hidden frames travel inside the shown ones.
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
	// Fold the rounding constant (+128) and black-level offset (-m.y*black) into the per-2x2 chroma offsets.
	bias := 128 - m.y*black
	if a == nil {
		p.toRGBAOpaque(dst, m, bias, w, h)
		return
	}
	p.toRGBAAlpha(dst, a, m, bias, w, h)
}

func (p *yuvPlanes) toRGBAOpaque(dst *image.RGBA, m yuvMatrix, bias int32, w, h int) {
	cw := (w + 1) >> 1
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
		col := 0
		for ; col+1 < w; col += 2 {
			cc := col >> 1
			d := int32(us[cc]) - 128
			e := int32(vs[cc]) - 128
			rvE := rv*e + bias
			gUV := -gu*d - gv*e + bias
			buD := bu*d + bias
			o := col << 2
			binary.LittleEndian.PutUint32(out0[o:], packOpaquePixel(int32(y0[col]), yScale, rvE, gUV, buD))
			binary.LittleEndian.PutUint32(out0[o+4:], packOpaquePixel(int32(y0[col+1]), yScale, rvE, gUV, buD))
			binary.LittleEndian.PutUint32(out1[o:], packOpaquePixel(int32(y1[col]), yScale, rvE, gUV, buD))
			binary.LittleEndian.PutUint32(out1[o+4:], packOpaquePixel(int32(y1[col+1]), yScale, rvE, gUV, buD))
		}
		if col < w {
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
		col := 0
		for ; col+1 < w; col += 2 {
			cc := col >> 1
			d := int32(us[cc]) - 128
			e := int32(vs[cc]) - 128
			rvE := rv*e + bias
			gUV := -gu*d - gv*e + bias
			buD := bu*d + bias
			o := col << 2
			binary.LittleEndian.PutUint32(out0[o:], packOpaquePixel(int32(y0[col]), yScale, rvE, gUV, buD))
			binary.LittleEndian.PutUint32(out0[o+4:], packOpaquePixel(int32(y0[col+1]), yScale, rvE, gUV, buD))
		}
		if col < w {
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
			if col&7 == 0 && col+8 <= w && binary.LittleEndian.Uint64(as0[col:])|binary.LittleEndian.Uint64(as1[col:]) == 0 {
				o := col << 2
				clear(out0[o : o+32])
				clear(out1[o : o+32])
				col += 8
				continue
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
				binary.LittleEndian.PutUint32(out0[o:], packOpaquePixel(int32(y0[col]), yScale, rvE, gUV, buD))
				binary.LittleEndian.PutUint32(out0[o+4:], packOpaquePixel(int32(y0[col+1]), yScale, rvE, gUV, buD))
				binary.LittleEndian.PutUint32(out1[o:], packOpaquePixel(int32(y1[col]), yScale, rvE, gUV, buD))
				binary.LittleEndian.PutUint32(out1[o+4:], packOpaquePixel(int32(y1[col+1]), yScale, rvE, gUV, buD))
				col += 2
				continue
			}
			var p00, p01, p10, p11 uint32
			if a00 != 0 {
				r, g, b := yuvToRGB(int32(y0[col]), yScale, rvE, gUV, buD)
				if a00 == 255 {
					p00 = uint32(r) | uint32(g)<<8 | uint32(b)<<16 | 0xff000000
				} else {
					p00 = packPremul(r, g, b, int32(a00))
				}
			}
			if a01 != 0 {
				r, g, b := yuvToRGB(int32(y0[col+1]), yScale, rvE, gUV, buD)
				if a01 == 255 {
					p01 = uint32(r) | uint32(g)<<8 | uint32(b)<<16 | 0xff000000
				} else {
					p01 = packPremul(r, g, b, int32(a01))
				}
			}
			if a10 != 0 {
				r, g, b := yuvToRGB(int32(y1[col]), yScale, rvE, gUV, buD)
				if a10 == 255 {
					p10 = uint32(r) | uint32(g)<<8 | uint32(b)<<16 | 0xff000000
				} else {
					p10 = packPremul(r, g, b, int32(a10))
				}
			}
			if a11 != 0 {
				r, g, b := yuvToRGB(int32(y1[col+1]), yScale, rvE, gUV, buD)
				if a11 == 255 {
					p11 = uint32(r) | uint32(g)<<8 | uint32(b)<<16 | 0xff000000
				} else {
					p11 = packPremul(r, g, b, int32(a11))
				}
			}
			binary.LittleEndian.PutUint32(out0[o:], p00)
			binary.LittleEndian.PutUint32(out0[o+4:], p01)
			binary.LittleEndian.PutUint32(out1[o:], p10)
			binary.LittleEndian.PutUint32(out1[o+4:], p11)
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
					r, g, b := yuvToRGB(int32(y0[col]), yScale, rvE, gUV, buD)
					if a00 == 255 {
						p00 = uint32(r) | uint32(g)<<8 | uint32(b)<<16 | 0xff000000
					} else {
						p00 = packPremul(r, g, b, int32(a00))
					}
				}
				if a10 != 0 {
					r, g, b := yuvToRGB(int32(y1[col]), yScale, rvE, gUV, buD)
					if a10 == 255 {
						p10 = uint32(r) | uint32(g)<<8 | uint32(b)<<16 | 0xff000000
					} else {
						p10 = packPremul(r, g, b, int32(a10))
					}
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
				r, g, b := yuvToRGB(int32(y0[col]), yScale, rvE, gUV, buD)
				if a00 == 255 {
					p00 = uint32(r) | uint32(g)<<8 | uint32(b)<<16 | 0xff000000
				} else {
					p00 = packPremul(r, g, b, int32(a00))
				}
			}
			if a01 != 0 {
				r, g, b := yuvToRGB(int32(y0[col+1]), yScale, rvE, gUV, buD)
				if a01 == 255 {
					p01 = uint32(r) | uint32(g)<<8 | uint32(b)<<16 | 0xff000000
				} else {
					p01 = packPremul(r, g, b, int32(a01))
				}
			}
			binary.LittleEndian.PutUint32(out0[o:], p00)
			binary.LittleEndian.PutUint32(out0[o+4:], p01)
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
				r, g, b := yuvToRGB(int32(y0[col]), yScale, rvE, gUV, buD)
				if a00 == 255 {
					binary.LittleEndian.PutUint32(out0[o:], uint32(r)|uint32(g)<<8|uint32(b)<<16|0xff000000)
				} else {
					binary.LittleEndian.PutUint32(out0[o:], packPremul(r, g, b, int32(a00)))
				}
			}
		}
	}
}

func yuvToRGB(y, yScale, rvE, gUV, buD int32) (r, g, b int32) {
	c := yScale * y
	return clamp8((c + rvE) >> 8), clamp8((c + gUV) >> 8), clamp8((c + buD) >> 8)
}

func packOpaquePixel(y, yScale, rvE, gUV, buD int32) uint32 {
	r, g, b := yuvToRGB(y, yScale, rvE, gUV, buD)
	return uint32(r) | uint32(g)<<8 | uint32(b)<<16 | 0xff000000
}

func packPremul(r, g, b, alpha int32) uint32 {
	rn := r*alpha + 127
	gn := g*alpha + 127
	bn := b*alpha + 127
	r = (rn + 1 + (rn >> 8)) >> 8
	g = (gn + 1 + (gn >> 8)) >> 8
	b = (bn + 1 + (bn >> 8)) >> 8
	return uint32(r) | uint32(g)<<8 | uint32(b)<<16 | uint32(alpha)<<24
}

func clamp8(v int32) int32 { return min(max(v, 0), 255) }
