package imgload

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

var (
	tRed   = color.NRGBA{255, 0, 0, 255}
	tGreen = color.NRGBA{0, 255, 0, 255}
	tBlue  = color.NRGBA{0, 0, 255, 255}
	tWhite = color.NRGBA{255, 255, 255, 255}
	tNone  = color.NRGBA{}
)

// row makes a 1-pixel-high image of the given pixels whose Rect starts at x.
func row(x int, px ...color.NRGBA) *image.NRGBA {
	m := image.NewNRGBA(image.Rect(x, 0, x+len(px), 1))
	for i, c := range px {
		m.SetNRGBA(x+i, 0, c)
	}
	return m
}

// pixels returns the pixels of a 1-pixel-high image.
func pixels(m *image.NRGBA) []color.NRGBA {
	var out []color.NRGBA
	for x := m.Rect.Min.X; x < m.Rect.Max.X; x++ {
		out = append(out, m.NRGBAAt(x, m.Rect.Min.Y))
	}
	return out
}

// playAll returns the canvases of n calls to Next (nil once it stops) and
// their delays.
func playAll(a *Anim, n int) ([][]color.NRGBA, []time.Duration) {
	p := a.Play()
	var canvases [][]color.NRGBA
	var delays []time.Duration
	for range n {
		m, d, ok := p.Next()
		if !ok {
			canvases = append(canvases, nil)
			continue
		}
		canvases = append(canvases, pixels(m))
		delays = append(delays, d)
	}
	return canvases, delays
}

func checkCanvases(t *testing.T, got, want [][]color.NRGBA) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%d canvases, want %d", len(got), len(want))
	}
	for i := range want {
		if !slices.Equal(got[i], want[i]) {
			t.Errorf("canvas %d: %v, want %v", i, got[i], want[i])
		}
	}
}

// The three dispose methods, replace and blend, and the restart after the
// last frame, on a 4×1 canvas.
func TestPlayerDispose(t *testing.T) {
	a := &Anim{W: 4, H: 1, Loops: 2, Frames: []Frame{
		{Img: row(0, tRed, tRed)},
		{Img: row(1, tGreen, tGreen), Dispose: DisposePrevious},
		{Img: row(2, tBlue, tNone), Dispose: DisposeBackground, Blend: true},
		{Img: row(0, tWhite)},
	}}
	c0 := []color.NRGBA{tRed, tRed, tNone, tNone}
	want := [][]color.NRGBA{
		c0,
		{tRed, tGreen, tGreen, tNone},
		{tRed, tRed, tBlue, tNone}, // green gone again; tNone blended shows through
		{tWhite, tRed, tNone, tNone},
		c0, // the second play starts from a clear canvas
		{tRed, tGreen, tGreen, tNone},
		{tRed, tRed, tBlue, tNone},
		{tWhite, tRed, tNone, tNone},
		nil, // played twice
		nil,
	}
	got, _ := playAll(a, len(want))
	checkCanvases(t, got, want)
}

// A canvas handed out is never changed by later frames.
func TestPlayerCanvasesImmutable(t *testing.T) {
	a := &Anim{W: 2, H: 1, Frames: []Frame{
		{Img: row(0, tRed, tRed), Dispose: DisposeBackground},
		{Img: row(1, tGreen), Dispose: DisposePrevious},
		{Img: row(0, tBlue)},
	}}
	p := a.Play()
	var imgs []*image.NRGBA
	var saved [][]byte
	for range 7 {
		m, _, _ := p.Next()
		imgs = append(imgs, m)
		saved = append(saved, slices.Clone(m.Pix))
	}
	for i, m := range imgs {
		if !bytes.Equal(m.Pix, saved[i]) {
			t.Errorf("canvas %d changed after it was returned", i)
		}
	}
}

func TestPlayerOrient(t *testing.T) {
	a := &Anim{W: 3, H: 1, Orient: 3, Frames: []Frame{{Img: row(0, tRed)}, {Img: row(1, tGreen)}}}
	got, _ := playAll(a, 2)
	checkCanvases(t, got, [][]color.NRGBA{{tNone, tNone, tRed}, {tNone, tGreen, tRed}})
}

func TestDrawFrameBlend(t *testing.T) {
	half := color.NRGBA{255, 0, 0, 128}
	for _, tc := range []struct {
		name     string
		dst, src color.NRGBA
		blend    bool
		want     color.NRGBA
	}{
		{"over opaque", tBlue, half, true, color.NRGBA{128, 0, 127, 255}},
		{"over transparent", tNone, half, true, half},
		{"transparent src", tBlue, tNone, true, tBlue},
		{"replace", tBlue, half, false, half},
		{"replace with transparent", tBlue, tNone, false, tNone},
	} {
		c := row(0, tc.dst)
		drawFrame(c, row(0, tc.src), tc.blend)
		if got := c.NRGBAAt(0, 0); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestFrameDelay(t *testing.T) {
	for d, want := range map[time.Duration]time.Duration{
		0:                     100 * time.Millisecond,
		10 * time.Millisecond: 100 * time.Millisecond,
		11 * time.Millisecond: 11 * time.Millisecond,
		2 * time.Second:       2 * time.Second,
	} {
		if got := frameDelay(d); got != want {
			t.Errorf("frameDelay(%v) = %v, want %v", d, got, want)
		}
	}
}

// encodeGIF makes a 4×1 GIF: red, then green at x=1..2 (dispose previous),
// then blue at x=2 with a transparent pixel at x=3 (dispose background),
// then white at x=0.
func encodeGIF(t *testing.T, loop int) []byte {
	t.Helper()
	pal := color.Palette{color.NRGBA{}, tRed, tGreen, tBlue, tWhite}
	frame := func(x int, idx ...uint8) *image.Paletted {
		m := image.NewPaletted(image.Rect(x, 0, x+len(idx), 1), pal)
		copy(m.Pix, idx)
		return m
	}
	g := &gif.GIF{
		Image:     []*image.Paletted{frame(0, 1, 1, 1, 1), frame(1, 2, 2), frame(2, 3, 0), frame(0, 4)},
		Delay:     []int{0, 5, 20, 1},
		Disposal:  []byte{gif.DisposalNone, gif.DisposalPrevious, gif.DisposalBackground, 0},
		LoopCount: loop,
		Config:    image.Config{ColorModel: pal, Width: 4, Height: 1},
	}
	var b bytes.Buffer
	if err := gif.EncodeAll(&b, g); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestDecodeGIFAnim(t *testing.T) {
	a, err := decodeAnim(encodeGIF(t, 0))
	if err != nil || a == nil {
		t.Fatalf("decodeAnim: %v, %v", a, err)
	}
	if a.W != 4 || a.H != 1 || a.Loops != 0 {
		t.Errorf("canvas %dx%d, loops %d", a.W, a.H, a.Loops)
	}
	got, delays := playAll(a, 4)
	checkCanvases(t, got, [][]color.NRGBA{
		{tRed, tRed, tRed, tRed},
		{tRed, tGreen, tGreen, tRed},
		{tRed, tRed, tBlue, tRed}, // the transparent pixel shows the red under it
		{tWhite, tRed, tNone, tNone},
	})
	ms := time.Millisecond
	if want := []time.Duration{100 * ms, 50 * ms, 200 * ms, 100 * ms}; !slices.Equal(delays, want) {
		t.Errorf("delays %v, want %v", delays, want)
	}
	if n, cost, ok := gifFrameCost(encodeGIF(t, 0)); n != 4 || !ok || cost != frameCost(4, 1)+frameCost(2, 1)*2+frameCost(1, 1) {
		t.Errorf("gifFrameCost: %d frames, cost %d, ok %v", n, cost, ok)
	}

	// The NETSCAPE loop count repeats the animation: plays = count+1.
	for loop, want := range map[int]int{0: 0, -1: 1, 2: 3} {
		a, err := decodeAnim(encodeGIF(t, loop))
		if err != nil || a.Loops != want {
			t.Errorf("LoopCount %d: Loops %d (%v), want %d", loop, a.Loops, err, want)
		}
	}
}

// hugeGIF is a GIF whose frames are 60000×60000 each: n image descriptors
// with one sub-block of junk LZW data each. image/gif would fail on it; it
// is only ever walked.
func hugeGIF(n int) []byte {
	b := []byte("GIF89a\x60\xea\x60\xea\x00\x00\x00")
	for range n {
		b = append(b, 0x2c, 0, 0, 0, 0, 0x60, 0xea, 0x60, 0xea, 0, 2, 1, 0, 0)
	}
	return append(b, 0x3b)
}

// An animation over maxAnimBytes is left to the still decoder, before any
// frame is decoded.
func TestGIFTooBig(t *testing.T) {
	n, cost, ok := gifFrameCost(hugeGIF(3))
	if n != 3 || !ok || cost <= maxAnimBytes {
		t.Fatalf("gifFrameCost: %d frames, cost %d, ok %v", n, cost, ok)
	}
	if a, err := decodeAnim(hugeGIF(3)); a != nil || err != nil {
		t.Errorf("decodeAnim: %v, %v; want nil, nil", a, err)
	}
}

// A GIF of one frame is not an animation.
func TestStillGIF(t *testing.T) {
	var b bytes.Buffer
	if err := gif.Encode(&b, image.NewPaletted(image.Rect(0, 0, 2, 2), color.Palette{tRed}), nil); err != nil {
		t.Fatal(err)
	}
	if a, err := decodeAnim(b.Bytes()); a != nil || err != nil {
		t.Errorf("decodeAnim: %v, %v; want nil, nil", a, err)
	}
}

type apngFrame struct {
	img            *image.NRGBA // Rect: its place on the canvas
	num, den       uint16       // delay fraction
	dispose, blend uint8
}

// pngParts encodes m as an RGBA PNG and returns its IHDR payload and its
// image data (all IDATs). m must have a pixel that is not opaque, so that
// png.Encode picks colour type 6 for every frame.
func pngParts(t *testing.T, m *image.NRGBA) (ihdr, data []byte) {
	t.Helper()
	m = &image.NRGBA{Pix: m.Pix, Stride: m.Stride, Rect: image.Rect(0, 0, m.Rect.Dx(), m.Rect.Dy())}
	var b bytes.Buffer
	if err := png.Encode(&b, m); err != nil {
		t.Fatal(err)
	}
	p := b.Bytes()[8:]
	for len(p) >= 12 {
		n := binary.BigEndian.Uint32(p)
		switch id, d := string(p[4:8]), p[8:8+n]; id {
		case "IHDR":
			ihdr = d
		case "IDAT":
			data = append(data, d...)
		}
		p = p[12+n:]
	}
	if ihdr[9] != 6 {
		t.Fatalf("frame encoded with colour type %d", ihdr[9])
	}
	return ihdr, data
}

// makeAPNG assembles an APNG with a w×h canvas. With def, the IDAT holds
// that default image, which is not a frame; otherwise the first frame.
func makeAPNG(t *testing.T, w, h int, plays uint32, def *image.NRGBA, frames []apngFrame) []byte {
	t.Helper()
	var b bytes.Buffer
	b.Write(pngSig)
	ihdr, _ := pngParts(t, frames[0].img)
	ihdr = bytes.Clone(ihdr)
	binary.BigEndian.PutUint32(ihdr, uint32(w))
	binary.BigEndian.PutUint32(ihdr[4:], uint32(h))
	writePNGChunk(&b, "IHDR", ihdr)
	actl := binary.BigEndian.AppendUint32(nil, uint32(len(frames)))
	writePNGChunk(&b, "acTL", binary.BigEndian.AppendUint32(actl, plays))
	seq := uint32(0)
	if def != nil {
		_, d := pngParts(t, def)
		writePNGChunk(&b, "IDAT", d)
	}
	for i, f := range frames {
		r := f.img.Rect
		fc := binary.BigEndian.AppendUint32(nil, seq)
		for _, v := range []int{r.Dx(), r.Dy(), r.Min.X, r.Min.Y} {
			fc = binary.BigEndian.AppendUint32(fc, uint32(v))
		}
		fc = binary.BigEndian.AppendUint16(fc, f.num)
		fc = binary.BigEndian.AppendUint16(fc, f.den)
		fc = append(fc, f.dispose, f.blend)
		writePNGChunk(&b, "fcTL", fc)
		seq++
		_, d := pngParts(t, f.img)
		if i == 0 && def == nil {
			writePNGChunk(&b, "IDAT", d)
		} else {
			writePNGChunk(&b, "fdAT", append(binary.BigEndian.AppendUint32(nil, seq), d...))
			seq++
		}
	}
	writePNGChunk(&b, "IEND", nil)
	return b.Bytes()
}

func TestDecodeAPNG(t *testing.T) {
	halfRed := color.NRGBA{255, 0, 0, 128}
	halfGreen := color.NRGBA{0, 255, 0, 128}
	frames := []apngFrame{
		{img: row(0, tRed, tRed, tRed, halfRed), num: 1, den: 10},
		{img: row(1, halfGreen, tGreen), num: 0, den: 0, dispose: 2, blend: 1},
		{img: row(2, tBlue, tNone), num: 25, den: 1000, dispose: 1},
		{img: row(0, tWhite, halfRed), num: 3, den: 100},
	}
	want := [][]color.NRGBA{
		{tRed, tRed, tRed, halfRed},
		{tRed, {127, 128, 0, 255}, tGreen, halfRed},
		{tRed, tRed, tBlue, tNone}, // source blending: the transparent pixel replaces
		{tWhite, halfRed, tNone, tNone},
	}
	ms := time.Millisecond
	wantDelays := []time.Duration{100 * ms, 100 * ms, 25 * ms, 30 * ms}
	for _, def := range []*image.NRGBA{nil, row(0, tWhite, tWhite, tWhite, halfRed)} {
		a, err := decodeAnim(makeAPNG(t, 4, 1, 2, def, frames))
		if err != nil || a == nil {
			t.Fatalf("default image %v: decodeAnim: %v, %v", def != nil, a, err)
		}
		if a.W != 4 || a.H != 1 || a.Loops != 2 || len(a.Frames) != 4 {
			t.Errorf("default image %v: canvas %dx%d, loops %d, %d frames", def != nil, a.W, a.H, a.Loops, len(a.Frames))
		}
		got, delays := playAll(a, 4)
		checkCanvases(t, got, want)
		if !slices.Equal(delays, wantDelays) {
			t.Errorf("delays %v, want %v", delays, wantDelays)
		}
	}

	// dispose previous on the first frame counts as background.
	a, err := decodeAnim(makeAPNG(t, 2, 1, 0, nil, []apngFrame{
		{img: row(0, tRed, halfRed), dispose: 2},
		{img: row(1, halfGreen), blend: 1},
	}))
	if err != nil || a == nil {
		t.Fatalf("decodeAnim: %v, %v", a, err)
	}
	got, _ := playAll(a, 2)
	checkCanvases(t, got, [][]color.NRGBA{{tRed, halfRed}, {tNone, halfGreen}})

	// A plain PNG is not an animation.
	var b bytes.Buffer
	png.Encode(&b, row(0, tRed))
	if a, err := decodeAnim(b.Bytes()); a != nil || err != nil {
		t.Errorf("plain PNG: %v, %v", a, err)
	}
}

// webpTestFrames draws the frames of testdata/anim-lossless.webp and
// anim-lossy.webp (made from them with libwebp's img2webp, the lossless one
// with -loop 2 and delays 80, 120, 200ms, the lossy one with -loop 0 and
// 50ms each): 32×32, a green square on transparency, then a red square
// added, then the green one gone and a half-transparent blue square added.
// The encoder stores the later frames as offset sub-frames, blended or not;
// the lossy file stores alpha in ALPH chunks.
func webpTestFrames() []*image.NRGBA {
	green := color.NRGBA{0, 200, 0, 255}
	red := color.NRGBA{220, 0, 0, 255}
	blue := color.NRGBA{0, 0, 230, 128}
	f0 := image.NewNRGBA(image.Rect(0, 0, 32, 32))
	fill(f0, image.Rect(2, 2, 14, 14), green)
	f1 := image.NewNRGBA(f0.Rect)
	copy(f1.Pix, f0.Pix)
	fill(f1, image.Rect(18, 4, 30, 16), red)
	f2 := image.NewNRGBA(f0.Rect)
	fill(f2, image.Rect(18, 4, 30, 16), red)
	fill(f2, image.Rect(6, 18, 22, 30), blue)
	return []*image.NRGBA{f0, f1, f2}
}

func fill(m *image.NRGBA, r image.Rectangle, c color.NRGBA) {
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			m.SetNRGBA(x, y, c)
		}
	}
}

func TestDecodeWebPAnim(t *testing.T) {
	ms := time.Millisecond
	for _, tc := range []struct {
		file   string
		tol    int // colour tolerance (lossy); alpha must match exactly
		loops  int
		delays []time.Duration
	}{
		{"anim-lossless.webp", 0, 2, []time.Duration{80 * ms, 120 * ms, 200 * ms}},
		{"anim-lossy.webp", 24, 0, []time.Duration{50 * ms, 50 * ms, 50 * ms}},
	} {
		path := filepath.Join("testdata", tc.file)
		img, meta, err := decodeWithMeta(path)
		if err != nil {
			t.Fatalf("%s: %v", tc.file, err)
		}
		a := meta.Anim
		if a == nil || a.W != 32 || a.H != 32 || len(a.Frames) != 3 || a.Loops != tc.loops {
			t.Fatalf("%s: anim %+v", tc.file, a)
		}
		p := a.Play()
		for i, want := range webpTestFrames() {
			m, d, ok := p.Next()
			if !ok {
				t.Fatalf("%s: stopped at frame %d", tc.file, i)
			}
			if i == 0 && !bytes.Equal(m.Pix, img.Pix) {
				t.Errorf("%s: decoded image is not the first frame", tc.file)
			}
			if d != tc.delays[i] {
				t.Errorf("%s frame %d: delay %v, want %v", tc.file, i, d, tc.delays[i])
			}
			if !closeNRGBA(m, want, tc.tol) {
				t.Errorf("%s frame %d: canvas differs from what was encoded", tc.file, i)
			}
		}
	}
}

// closeNRGBA reports whether a and b have the same size and alpha, and
// colours within tol where they are not transparent.
func closeNRGBA(a, b *image.NRGBA, tol int) bool {
	if a.Rect.Size() != b.Rect.Size() {
		return false
	}
	for y := range a.Rect.Dy() {
		for x := range a.Rect.Dx() {
			p := a.NRGBAAt(a.Rect.Min.X+x, a.Rect.Min.Y+y)
			q := b.NRGBAAt(b.Rect.Min.X+x, b.Rect.Min.Y+y)
			if p.A != q.A {
				return false
			}
			if p.A == 0 {
				continue
			}
			for _, d := range []int{int(p.R) - int(q.R), int(p.G) - int(q.G), int(p.B) - int(q.B)} {
				if d > tol || -d > tol {
					return false
				}
			}
		}
	}
	return true
}

// Decode without meta gives the first frame; a damaged animated WebP is an
// error naming the frame, not the still decoder's "invalid format".
func TestDecodeAnimFile(t *testing.T) {
	img, err := Decode(filepath.Join("testdata", "anim-lossless.webp"))
	if err != nil || !closeNRGBA(img, webpTestFrames()[0], 0) {
		t.Errorf("Decode: %v", err)
	}
	data, err := os.ReadFile(filepath.Join("testdata", "anim-lossless.webp"))
	if err != nil {
		t.Fatal(err)
	}
	// Break the last frame's VP8L signature byte.
	i := bytes.LastIndex(data, []byte("VP8L"))
	data[i+8] ^= 0xff
	path := filepath.Join(t.TempDir(), "broken.webp")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Decode(path); err == nil || !bytes.Contains([]byte(err.Error()), []byte("frame 3")) {
		t.Errorf("broken frame: %v", err)
	}
}

// The loader counts an animation's frames against its byte budget.
func TestEntrySizeCountsAnim(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 4, 4))
	a := &Anim{Frames: []Frame{{Img: image.NewNRGBA(image.Rect(0, 0, 2, 2))}, {Img: image.NewNRGBA(image.Rect(0, 0, 3, 1))}}}
	e := &entry{img: img, meta: Meta{Anim: a}}
	if got := e.size(); got != 64+16+12 {
		t.Errorf("size %d, want %d", got, 64+16+12)
	}
}
