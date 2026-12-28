package pet

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"math"
	"math/bits"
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

// webmFile is what demuxClipEBML reads of a WebM file. A video frame with alpha is a BlockGroup, as only a BlockGroup has additions; one without may be a SimpleBlock.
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

// Matroska / WebM EBML element IDs read by demuxClip.
const (
	idEBML            = 0x1A45DFA3
	idSegment         = 0x18538067
	idInfo            = 0x1549A966
	idTimecodeScale   = 0x2AD7B1
	idDuration        = 0x4489
	idTracks          = 0x1654AE6B
	idTrackEntry      = 0xAE
	idTrackNumber     = 0xD7
	idTrackType       = 0x83
	idCodecID         = 0x86
	idDefaultDuration = 0x23E383
	idVideo           = 0xE0
	idPixelWidth      = 0xB0
	idPixelHeight     = 0xBA
	idCluster         = 0x1F43B675
	idClusterTimecode = 0xE7
	idSimpleBlock     = 0xA3
	idBlockGroup      = 0xA0
	idBlock           = 0xA1
	idBlockAdditions  = 0x75A1
	idBlockMore       = 0xA6
	idBlockAddID      = 0xEE
	idBlockAdditional = 0xA5
	idSeekHead        = 0x114D9B74
	idCues            = 0x1C53BB6B
	idTags            = 0x1254C367
	idChapters        = 0x1043A770
	idAttachments     = 0x1941A469
)

// demuxClip reads the VP9 video track of a WebM file by zero-copy scanning of its EBML elements, falling back to ebml.Unmarshal for non-standard layouts.
func demuxClip(data []byte) (*clip, error) {
	c, fallback, err := demuxClipFast(data)
	if fallback {
		return demuxClipEBML(data)
	}
	return c, err
}

func isSegmentLevelID(id uint32) bool {
	switch id {
	case idEBML, idSegment, idSeekHead, idInfo, idTracks, idCluster, idCues, idTags, idChapters, idAttachments:
		return true
	}
	return false
}

func readEBMLID(b []byte) (uint32, int, bool) {
	if len(b) == 0 {
		return 0, 0, false
	}
	b0 := b[0]
	switch {
	case b0&0x80 != 0:
		return uint32(b0), 1, true
	case b0&0x40 != 0:
		if len(b) < 2 {
			return 0, 0, false
		}
		return uint32(b0)<<8 | uint32(b[1]), 2, true
	case b0&0x20 != 0:
		if len(b) < 3 {
			return 0, 0, false
		}
		return uint32(b0)<<16 | uint32(b[1])<<8 | uint32(b[2]), 3, true
	case b0&0x10 != 0:
		if len(b) < 4 {
			return 0, 0, false
		}
		return uint32(b0)<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3]), 4, true
	default:
		return 0, 0, false
	}
}

func readEBMLSize(b []byte) (uint64, int, bool, bool) {
	if len(b) == 0 {
		return 0, 0, false, false
	}
	b0 := b[0]
	if b0 == 0 {
		return 0, 0, false, false
	}
	n := bits.LeadingZeros8(b0) + 1
	if len(b) < n {
		return 0, 0, false, false
	}
	val := uint64(b0 &^ (0x80 >> (n - 1)))
	for i := 1; i < n; i++ {
		val = val<<8 | uint64(b[i])
	}
	unk := val == (uint64(1)<<(7*n))-1
	return val, n, unk, true
}

func readEBMLUint(b []byte) (uint64, bool) {
	if len(b) > 8 {
		return 0, false
	}
	var v uint64
	for _, c := range b {
		v = v<<8 | uint64(c)
	}
	return v, true
}

func readEBMLFloat(b []byte) (float64, bool) {
	switch len(b) {
	case 0:
		return 0, true
	case 4:
		return float64(math.Float32frombits(binary.BigEndian.Uint32(b))), true
	case 8:
		return math.Float64frombits(binary.BigEndian.Uint64(b)), true
	default:
		return 0, false
	}
}

func demuxClipFast(data []byte) (out *clip, fallback bool, err error) {
	// Locate the Segment element at the top level.
	pos := 0
	segStart, segEnd := -1, -1
	for pos < len(data) {
		id, idLen, ok := readEBMLID(data[pos:])
		if !ok {
			return nil, true, nil
		}
		pos += idLen
		sz, szLen, unk, ok := readEBMLSize(data[pos:])
		if !ok {
			return nil, true, nil
		}
		pos += szLen
		if id == idSegment {
			segStart = pos
			if unk {
				segEnd = len(data)
			} else {
				if sz > uint64(len(data)-pos) {
					return nil, true, nil
				}
				segEnd = pos + int(sz)
			}
			break
		}
		if unk || sz > uint64(len(data)-pos) {
			return nil, true, nil
		}
		pos += int(sz)
	}
	if segStart < 0 {
		return nil, true, nil
	}

	var (
		scale         uint64 = 1_000_000 // Matroska's default: timecodes in milliseconds.
		infoDuration  float64
		track         uint64
		foundVideo    bool
		frameDuration uint64
		sawCluster    bool
		sorted        = true
		prevAt        time.Duration
	)
	c := &clip{}

	pos = segStart
	for pos < segEnd {
		id, idLen, ok := readEBMLID(data[pos:segEnd])
		if !ok {
			return nil, true, nil
		}
		pos += idLen
		sz, szLen, unk, ok := readEBMLSize(data[pos:segEnd])
		if !ok {
			return nil, true, nil
		}
		pos += szLen

		switch id {
		case idInfo:
			if unk || sawCluster || sz > uint64(segEnd-pos) {
				return nil, true, nil
			}
			end := pos + int(sz)
			for p := pos; p < end; {
				cid, cl, ok := readEBMLID(data[p:end])
				if !ok {
					return nil, true, nil
				}
				p += cl
				csz, sl, cunk, ok := readEBMLSize(data[p:end])
				if !ok || cunk || csz > uint64(end-p-sl) {
					return nil, true, nil
				}
				p += sl
				body := data[p : p+int(csz)]
				p += int(csz)
				switch cid {
				case idTimecodeScale:
					v, ok := readEBMLUint(body)
					if !ok {
						return nil, true, nil
					}
					if v != 0 {
						scale = v
					}
				case idDuration:
					v, ok := readEBMLFloat(body)
					if !ok {
						return nil, true, nil
					}
					infoDuration = v
				}
			}
			pos = end

		case idTracks:
			if unk || sawCluster || sz > uint64(segEnd-pos) {
				return nil, true, nil
			}
			end := pos + int(sz)
			for p := pos; p < end; {
				cid, cl, ok := readEBMLID(data[p:end])
				if !ok {
					return nil, true, nil
				}
				p += cl
				csz, sl, cunk, ok := readEBMLSize(data[p:end])
				if !ok || cunk || csz > uint64(end-p-sl) {
					return nil, true, nil
				}
				p += sl
				teEnd := p + int(csz)
				if cid == idTrackEntry && !foundVideo {
					var (
						tNum, tType, tDefDur uint64
						codec                []byte
						hasVideo             bool
						pw, ph               uint64
					)
					for q := p; q < teEnd; {
						tid, tl, ok := readEBMLID(data[q:teEnd])
						if !ok {
							return nil, true, nil
						}
						q += tl
						tsz, tsl, tunk, ok := readEBMLSize(data[q:teEnd])
						if !ok || tunk || tsz > uint64(teEnd-q-tsl) {
							return nil, true, nil
						}
						q += tsl
						tb := data[q : q+int(tsz)]
						q += int(tsz)
						switch tid {
						case idTrackNumber:
							v, ok := readEBMLUint(tb)
							if !ok {
								return nil, true, nil
							}
							tNum = v
						case idTrackType:
							v, ok := readEBMLUint(tb)
							if !ok {
								return nil, true, nil
							}
							tType = v
						case idCodecID:
							codec = tb
						case idDefaultDuration:
							v, ok := readEBMLUint(tb)
							if !ok {
								return nil, true, nil
							}
							tDefDur = v
						case idVideo:
							hasVideo = true
							for r := 0; r < len(tb); {
								vid, vl, ok := readEBMLID(tb[r:])
								if !ok {
									return nil, true, nil
								}
								r += vl
								vsz, vsl, vunk, ok := readEBMLSize(tb[r:])
								if !ok || vunk || vsz > uint64(len(tb)-r-vsl) {
									return nil, true, nil
								}
								r += vsl
								vb := tb[r : r+int(vsz)]
								r += int(vsz)
								switch vid {
								case idPixelWidth:
									v, ok := readEBMLUint(vb)
									if !ok {
										return nil, true, nil
									}
									pw = v
								case idPixelHeight:
									v, ok := readEBMLUint(vb)
									if !ok {
										return nil, true, nil
									}
									ph = v
								}
							}
						}
					}
					if tType == trackVideo && hasVideo {
						if string(codec) != "V_VP9" {
							return nil, false, fmt.Errorf("the video is %s, not VP9", string(codec))
						}
						track, frameDuration = tNum, tDefDur
						foundVideo = true
						c.width, c.height = int(pw), int(ph)
					}
				}
				p = teEnd
			}
			pos = end

		case idCluster:
			if track == 0 {
				return nil, true, nil
			}
			if !sawCluster {
				sawCluster = true
				capHint := min(max(len(data)/2048, 32), 1024)
				c.frames = make([]clipFrame, 0, capHint)
			}
			clEnd := segEnd
			if !unk {
				if sz > uint64(segEnd-pos) {
					return nil, true, nil
				}
				clEnd = pos + int(sz)
			}
			var clusterTC uint64
			clusterStart := len(c.frames)
			p := pos
			for p < clEnd {
				elemStart := p
				cid, cl, ok := readEBMLID(data[p:clEnd])
				if !ok {
					return nil, true, nil
				}
				if unk && isSegmentLevelID(cid) {
					p = elemStart
					break
				}
				p += cl
				csz, sl, cunk, ok := readEBMLSize(data[p:clEnd])
				if !ok || cunk || csz > uint64(clEnd-p-sl) {
					return nil, true, nil
				}
				p += sl
				body := data[p : p+int(csz)]
				p += int(csz)

				switch cid {
				case idClusterTimecode:
					v, ok := readEBMLUint(body)
					if !ok {
						return nil, true, nil
					}
					if len(c.frames) > clusterStart && v != clusterTC {
						delta := time.Duration(int64(v-clusterTC) * int64(scale))
						for i := clusterStart; i < len(c.frames); i++ {
							c.frames[i].at += delta
						}
						sorted = false
					}
					clusterTC = v

				case idSimpleBlock:
					at, color, match, err := parseBlock(body, track, clusterTC, scale)
					if err != nil {
						return nil, false, err
					}
					if match {
						if len(c.frames) > 0 && at < prevAt {
							sorted = false
						}
						prevAt = at
						c.frames = append(c.frames, clipFrame{at: at, color: color})
					}

				case idBlockGroup:
					var blockRaw, alpha []byte
					for q := 0; q < len(body); {
						gid, gl, ok := readEBMLID(body[q:])
						if !ok {
							return nil, true, nil
						}
						q += gl
						gsz, gsl, gunk, ok := readEBMLSize(body[q:])
						if !ok || gunk || gsz > uint64(len(body)-q-gsl) {
							return nil, true, nil
						}
						q += gsl
						gb := body[q : q+int(gsz)]
						q += int(gsz)
						switch gid {
						case idBlock:
							blockRaw = gb
						case idBlockAdditions:
							for r := 0; r < len(gb); {
								aid, al, ok := readEBMLID(gb[r:])
								if !ok {
									return nil, true, nil
								}
								r += al
								asz, asl, aunk, ok := readEBMLSize(gb[r:])
								if !ok || aunk || asz > uint64(len(gb)-r-asl) {
									return nil, true, nil
								}
								r += asl
								ab := gb[r : r+int(asz)]
								r += int(asz)
								if aid != idBlockMore {
									continue
								}
								var addID uint64
								var additional []byte
								for s := 0; s < len(ab); {
									mid, ml, ok := readEBMLID(ab[s:])
									if !ok {
										return nil, true, nil
									}
									s += ml
									msz, msl, munk, ok := readEBMLSize(ab[s:])
									if !ok || munk || msz > uint64(len(ab)-s-msl) {
										return nil, true, nil
									}
									s += msl
									mb := ab[s : s+int(msz)]
									s += int(msz)
									switch mid {
									case idBlockAddID:
										v, ok := readEBMLUint(mb)
										if !ok {
											return nil, true, nil
										}
										addID = v
									case idBlockAdditional:
										additional = mb
									}
								}
								if addID == alphaAddID || addID == 0 {
									alpha = additional
								}
							}
						}
					}
					if len(blockRaw) > 0 {
						at, color, match, err := parseBlock(blockRaw, track, clusterTC, scale)
						if err != nil {
							return nil, false, err
						}
						if match {
							if len(c.frames) > 0 && at < prevAt {
								sorted = false
							}
							prevAt = at
							c.frames = append(c.frames, clipFrame{at: at, color: color, alpha: alpha})
						}
					}
				}
			}
			pos = p

		default:
			if unk || sz > uint64(segEnd-pos) {
				return nil, true, nil
			}
			pos += int(sz)
		}
	}

	if track == 0 {
		return nil, false, errors.New("no video track")
	}
	if len(c.frames) == 0 {
		return nil, false, errors.New("no video frames")
	}
	if !sorted {
		slices.SortStableFunc(c.frames, func(a, b clipFrame) int { return cmp.Compare(a.at, b.at) })
	}
	last := c.frames[len(c.frames)-1].at
	switch {
	case infoDuration > 0:
		c.duration = time.Duration(infoDuration * float64(scale))
	case frameDuration > 0:
		c.duration = last + time.Duration(frameDuration)
	case len(c.frames) > 1:
		c.duration = last + last/time.Duration(len(c.frames)-1)
	}
	c.duration = max(c.duration, last)
	return c, false, nil
}

func parseBlock(raw []byte, track, cluster, scale uint64) (at time.Duration, color []byte, match bool, err error) {
	trackNum, n, _, ok := readEBMLSize(raw)
	if !ok || len(raw) < n+3 {
		return 0, nil, false, errors.New("truncated video block")
	}
	if trackNum != track {
		return 0, nil, false, nil
	}
	relTC := int16(binary.BigEndian.Uint16(raw[n : n+2]))
	flags := raw[n+2]
	at = time.Duration((int64(cluster) + int64(relTC)) * int64(scale))
	if flags&0x06 == 0 {
		return at, raw[n+3:], true, nil
	}
	b, err := ebml.UnmarshalBlock(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return 0, nil, false, err
	}
	if len(b.Data) != 1 {
		return 0, nil, false, fmt.Errorf("a video block holds %d frames, not one", len(b.Data))
	}
	return at, b.Data[0], true, nil
}

// demuxClipEBML is the reflection-based ebml-go fallback used for non-standard layouts and parity tests.
func demuxClipEBML(data []byte) (*clip, error) {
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
				o := col << 2
				if a0|a1 == 0 {
					o0 := out0[o : o+32]
					o1 := out1[o : o+32]
					binary.LittleEndian.PutUint64(o0[0:], 0)
					binary.LittleEndian.PutUint64(o0[8:], 0)
					binary.LittleEndian.PutUint64(o0[16:], 0)
					binary.LittleEndian.PutUint64(o0[24:], 0)
					binary.LittleEndian.PutUint64(o1[0:], 0)
					binary.LittleEndian.PutUint64(o1[8:], 0)
					binary.LittleEndian.PutUint64(o1[16:], 0)
					binary.LittleEndian.PutUint64(o1[24:], 0)
					col += 8
					continue
				}
				if a0&a1 == ^uint64(0) {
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
				p00 = packPremulYUV(int32(y0[col]), yScale, rvE, gUV, buD, uint32(a00))
			}
			if a01 != 0 {
				p01 = packPremulYUV(int32(y0[col+1]), yScale, rvE, gUV, buD, uint32(a01))
			}
			if a10 != 0 {
				p10 = packPremulYUV(int32(y1[col]), yScale, rvE, gUV, buD, uint32(a10))
			}
			if a11 != 0 {
				p11 = packPremulYUV(int32(y1[col+1]), yScale, rvE, gUV, buD, uint32(a11))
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
					p00 = packPremulYUV(int32(y0[col]), yScale, rvE, gUV, buD, uint32(a00))
				}
				if a10 != 0 {
					p10 = packPremulYUV(int32(y1[col]), yScale, rvE, gUV, buD, uint32(a10))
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
				p00 = packPremulYUV(int32(y0[col]), yScale, rvE, gUV, buD, uint32(a00))
			}
			if a01 != 0 {
				p01 = packPremulYUV(int32(y0[col+1]), yScale, rvE, gUV, buD, uint32(a01))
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
				binary.LittleEndian.PutUint32(out0[o:], packPremulYUV(int32(y0[col]), yScale, rvE, gUV, buD, uint32(a00)))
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

func packPremulYUV(y, yScale, rvE, gUV, buD int32, alpha uint32) uint32 {
	c := yScale * y
	r := uint64(clamp8((c + rvE) >> 8))
	g := uint64(clamp8((c + gUV) >> 8))
	b := uint64(clamp8((c + buD) >> 8))
	return packPremul(r, g, b, alpha)
}

// packPremul premultiplies 8-bit r, g, b by alpha using 16-bit SWAR lanes
// inside a uint64; exact for all r, g, b, alpha in [0, 255].
func packPremul(r, g, b uint64, alpha uint32) uint32 {
	rgb := r | g<<16 | b<<32
	n := rgb*uint64(alpha) + 0x0000_007f_007f_007f
	t := n + 0x0000_0001_0001_0001 + ((n >> 8) & 0x0000_00ff_00ff_00ff)
	return uint32((t>>8)&0xff) | uint32((t>>16)&0xff00) | uint32((t>>24)&0xff0000) | alpha<<24
}

func clamp8(v int32) int32 { return min(max(v, 0), 255) }
