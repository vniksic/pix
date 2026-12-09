package imgload

import (
	"image"
	"time"
)

// Anim is a decoded animation (GIF, WebP, APNG): frames drawn one after
// another onto a canvas. Frames keep only their own area, so an animation
// that changes a small part of the picture costs little memory; Player
// composes the full canvases as it plays. An Anim is never modified once
// decoded, so any number of players may share it.
type Anim struct {
	W, H   int // canvas size, before Orient
	Frames []Frame
	Loops  int // times the whole animation plays; 0 = forever
	Orient int // EXIF orientation applied to every canvas (1..8; else none)
}

// Dispose says what becomes of a frame's area before the next frame is drawn.
type Dispose uint8

const (
	DisposeNone       Dispose = iota // the frame stays on the canvas
	DisposeBackground                // its area is cleared to transparent
	DisposePrevious                  // its area goes back to what it was before
)

// Frame is one frame of an Anim.
type Frame struct {
	Img     *image.NRGBA // the frame's pixels; Img.Rect is its place on the canvas
	Delay   time.Duration
	Blend   bool // alpha-composite over the canvas; false: replace its area
	Dispose Dispose
}

// maxAnimBytes bounds the pixel memory of an animation's decoded frames
// (each frame's own area, as NRGBA). A bigger animation is shown still, as
// its first frame.
const maxAnimBytes = 1 << 29 // 512 MiB

// frameCost is what a w×h frame counts against maxAnimBytes: its pixels,
// plus an allowance so that a huge number of tiny frames counts too.
func frameCost(w, h int) int64 { return int64(w)*int64(h)*4 + 256 }

// minDelay and defaultDelay: like browsers, a frame meant to be shown for
// 10ms or less is shown for 100ms, which is what such files expect.
const (
	minDelay     = 10 * time.Millisecond
	defaultDelay = 100 * time.Millisecond
)

func frameDelay(d time.Duration) time.Duration {
	if d <= minDelay {
		return defaultDelay
	}
	return d
}

// Bytes is the pixel memory the frames hold.
func (a *Anim) Bytes() int64 {
	var n int64
	for _, f := range a.Frames {
		n += int64(len(f.Img.Pix))
	}
	return n
}

// Player composes the canvases of an Anim in order. It is not safe for
// concurrent use.
type Player struct {
	a     *Anim
	next  int // index of the frame Next draws
	plays int // complete plays so far
	// base is the canvas the next frame is drawn on, before clear (the
	// area a DisposeBackground frame left) is cleared from it. base is
	// never modified, since Next may have handed it out: each frame is
	// drawn on a copy, so DisposePrevious only has to keep base as it was.
	base  *image.NRGBA
	clear image.Rectangle
}

// Play returns a player whose first Next is the first frame.
func (a *Anim) Play() *Player {
	p := &Player{a: a}
	p.restart()
	return p
}

func (p *Player) restart() {
	p.next = 0
	p.base = image.NewNRGBA(image.Rect(0, 0, p.a.W, p.a.H))
	p.clear = image.Rectangle{}
}

// Next returns the canvas showing the next frame, with the EXIF
// orientation applied, and how long to show it. Each call returns a new
// image, never modified afterwards. After the last frame the animation
// starts over from a clear canvas, unless it has played Loops times: then
// ok is false (and the last canvas returned stays the final picture).
func (p *Player) Next() (img *image.NRGBA, delay time.Duration, ok bool) {
	a := p.a
	if len(a.Frames) == 0 {
		return nil, 0, false
	}
	if p.next == len(a.Frames) {
		p.plays++
		if a.Loops > 0 && p.plays >= a.Loops {
			return nil, 0, false
		}
		p.restart()
	}
	f := a.Frames[p.next]
	p.next++

	c := image.NewNRGBA(p.base.Rect)
	copy(c.Pix, p.base.Pix)
	clearRect(c, p.clear)
	drawFrame(c, f.Img, f.Blend)
	switch f.Dispose {
	case DisposeNone:
		p.base, p.clear = c, image.Rectangle{}
	case DisposeBackground:
		p.base, p.clear = c, f.Img.Rect
	case DisposePrevious:
		// base and clear stay: the canvas as it was before this frame.
	}
	return orient(c, a.Orient), f.Delay, true
}

// clearRect makes r (clipped to c) transparent black.
func clearRect(c *image.NRGBA, r image.Rectangle) {
	r = r.Intersect(c.Rect)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		clear(c.Pix[c.PixOffset(r.Min.X, y):c.PixOffset(r.Max.X, y)])
	}
}

// drawFrame draws src at src.Rect (clipped to c): replacing the pixels
// under it, or with blend alpha-compositing it over them (the WebP
// container spec's formula, on non-premultiplied colour).
func drawFrame(c, src *image.NRGBA, blend bool) {
	r := src.Rect.Intersect(c.Rect)
	if r.Empty() {
		return
	}
	n := 4 * r.Dx()
	for y := r.Min.Y; y < r.Max.Y; y++ {
		d := c.Pix[c.PixOffset(r.Min.X, y):][:n:n]
		s := src.Pix[src.PixOffset(r.Min.X, y):][:n:n]
		if !blend {
			copy(d, s)
			continue
		}
		for i := 0; i < n; i += 4 {
			sa := uint32(s[i+3])
			switch {
			case sa == 0xff || d[i+3] == 0:
				copy(d[i:i+4], s[i:i+4])
			case sa == 0:
				// dst shows through unchanged
			default:
				sw := sa * 0xff                    // src weight, scaled by 255
				dw := uint32(d[i+3]) * (0xff - sa) // dst weight, scaled by 255
				ow := sw + dw
				for k := range 3 {
					d[i+k] = uint8((uint32(s[i+k])*sw + uint32(d[i+k])*dw + ow/2) / ow)
				}
				d[i+3] = uint8((ow + 0x7f) / 0xff)
			}
		}
	}
}
