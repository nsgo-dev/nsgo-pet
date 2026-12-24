// Command art draws the example's pet, Dot, as sprite sheets into resources/pets/dot/sheets: a round creature made of circles alone, so the example ships no one else's art, and its silhouette for the tray into tray.png. Run it from examples/minimal with go run ./art.
package main

import (
	"image"
	"image/color"
	"image/png"
	"log"
	"math"
	"os"
	"path/filepath"
)

// The pet shows at 120 by 120 points and is drawn at twice as many pixels.
const size = 240

// pose is one frame: how far the body is squashed, lifted and leans, how open the eyes are and where they look, and what the mouth does.
type pose struct {
	squash, lift, lean, eyes, look, smile float64
	dots                                  int
}

var clips = map[string]struct {
	frames int
	pose   func(t float64) pose
}{
	"idle": {12, func(t float64) pose {
		p := pose{squash: .03 * math.Sin(2*math.Pi*t), eyes: 1, smile: .5}
		if t > .7 && t < .85 {
			p.eyes = .1
		}
		return p
	}},
	"hop": {10, func(t float64) pose {
		up := math.Sin(math.Pi * t)
		return pose{squash: -.1 * up, lift: 44 * up, eyes: 1, smile: 1}
	}},
	"dangle": {8, func(t float64) pose {
		return pose{squash: -.12, lift: 24, lean: .16 * math.Sin(2*math.Pi*t), eyes: 1.25, smile: -.4}
	}},
	"busy": {12, func(t float64) pose {
		return pose{squash: .02 * math.Sin(4*math.Pi*t), eyes: .55, look: math.Sin(2 * math.Pi * t), smile: .1, dots: 1 + int(t*3)}
	}},
}

func main() {
	dir := filepath.Join("resources", "pets", "dot", "sheets")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		log.Fatal(err)
	}
	for name, c := range clips {
		sheet := image.NewNRGBA(image.Rect(0, 0, size*c.frames, size))
		for i := range c.frames {
			draw(sheet, i*size, c.pose(float64(i)/float64(c.frames)))
		}
		save(filepath.Join(dir, name+".png"), sheet)
	}
	save("tray.png", tray())
}

func save(name string, img image.Image) {
	f, err := os.Create(name)
	if err != nil {
		log.Fatal(err)
	}
	if err := png.Encode(f, img); err != nil {
		log.Fatal(err)
	}
	if err := f.Close(); err != nil {
		log.Fatal(err)
	}
}

// tray is Dot in silhouette with its eyes left out, for the menu bar to color.
func tray() image.Image {
	const side, n = 44, 4
	img := image.NewNRGBA(image.Rect(0, 0, side, side))
	for y := range side {
		for x := range side {
			covered := 0
			for i := range n * n {
				px, py := float64(x)+(float64(i%n)+.5)/n, float64(y)+(float64(i/n)+.5)/n
				eye := ellipse(px, py, 16, 19, 3, 4.5) || ellipse(px, py, 28, 19, 3, 4.5)
				body := ellipse(px, py, 22, 21, 17, 17) || ellipse(px, py, 15, 39, 5, 3) || ellipse(px, py, 29, 39, 5, 3)
				if body && !eye {
					covered++
				}
			}
			img.SetNRGBA(x, y, color.NRGBA{A: uint8(covered * 255 / (n * n))})
		}
	}
	return img
}

// draw paints p into the frame whose left edge is at x0, each pixel the average of sixteen samples.
func draw(img *image.NRGBA, x0 int, p pose) {
	const n = 4
	for y := range size {
		for x := range size {
			var r, g, b, a float64
			for sy := range n {
				for sx := range n {
					c := sample(p, float64(x)+(float64(sx)+.5)/n, float64(y)+(float64(sy)+.5)/n)
					alpha := float64(c.A) / 255
					r, g, b, a = r+float64(c.R)*alpha, g+float64(c.G)*alpha, b+float64(c.B)*alpha, a+alpha
				}
			}
			if a > 0 {
				img.SetNRGBA(x0+x, y, color.NRGBA{uint8(r/a + .5), uint8(g/a + .5), uint8(b/a + .5), uint8(a/(n*n)*255 + .5)})
			}
		}
	}
}

func ellipse(x, y, cx, cy, rx, ry float64) bool {
	dx, dy := (x-cx)/rx, (y-cy)/ry
	return dx*dx+dy*dy <= 1
}

// sample is the color at a point of the frame, the topmost part first.
func sample(p pose, x, y float64) color.NRGBA {
	const ground, radius = 226.0, 78.0
	ry, rx := radius*(1-p.squash), radius*(1+p.squash)
	cx, cy := size/2.0, ground-ry-p.lift
	// Lean about the top of the head, as something held there swings.
	top := cy - ry
	x, y = cx+(x-cx)*math.Cos(p.lean)+(y-top)*math.Sin(p.lean), top-(x-cx)*math.Sin(p.lean)+(y-top)*math.Cos(p.lean)

	ink := color.NRGBA{0x24, 0x2b, 0x4a, 0xff}
	for i := range p.dots {
		if ellipse(x, y, cx-26+26*float64(i), cy-ry-24, 8, 8) {
			return color.NRGBA{0x5b, 0x8d, 0xef, 0xff}
		}
	}
	for _, side := range []float64{-1, 1} {
		ex, ey := cx+side*27+p.look*7, cy-12
		if p.eyes > .3 && ellipse(x, y, ex+4, ey-6*p.eyes, 4, 4) {
			return color.NRGBA{0xff, 0xff, 0xff, 0xff}
		}
		if ellipse(x, y, ex, ey, 11, 15*p.eyes) {
			return ink
		}
		if ellipse(x, y, cx+side*47, cy+14, 11, 7) {
			return color.NRGBA{0xff, 0x9f, 0xa8, 0xff}
		}
	}
	// The mouth is an arc, turned over for a frown.
	if d := math.Abs(x - cx); d < 13 {
		curve := cy + 17 + 10*p.smile*(1-d*d/169)
		if math.Abs(y-curve) < 3 {
			return ink
		}
	}
	if ellipse(x, y, cx, cy, rx, ry) {
		if ellipse(x, y, cx-22, cy-34, rx*.5, ry*.36) {
			return color.NRGBA{0xff, 0xdf, 0x7d, 0xff}
		}
		return color.NRGBA{0xff, 0xcf, 0x4a, 0xff}
	}
	for _, side := range []float64{-1, 1} {
		if ellipse(x, y, cx+side*30, cy+ry-2, 20, 11) {
			return color.NRGBA{0xf0, 0x9a, 0x32, 0xff}
		}
	}
	return color.NRGBA{}
}
