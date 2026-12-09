package imgload

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/gif"
	"image/png"
	"time"

	"golang.org/x/image/webp"
)

// decodeAnim decodes data as an animation if it is an animated GIF, WebP
// or PNG (APNG) of at least two frames whose frames fit maxAnimBytes.
// Anything else (a still image, an unknown format, too big an animation)
// gives nil and no error, so the caller decodes a still image instead.
func decodeAnim(data []byte) (*Anim, error) {
	var (
		a   *Anim
		err error
	)
	switch {
	case bytes.HasPrefix(data, []byte("GIF8")):
		a, err = decodeGIFAnim(data)
	case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		a, err = decodeWebPAnim(data)
	case bytes.HasPrefix(data, pngSig):
		a, err = decodeAPNG(data)
	}
	if err != nil || a == nil || len(a.Frames) < 2 {
		return nil, err
	}
	return a, nil
}

// errAnimTooBig makes decodeAnim give up on an animation before decoding
// its frames; the file is then shown still.
var errAnimTooBig = errors.New("animation too big")

// animBudget checks a canvas and the running total of frame costs.
func animBudget(w, h int, total int64) error {
	if err := checkConfig(image.Config{Width: w, Height: h}, nil); err != nil {
		return err
	}
	if total > maxAnimBytes {
		return errAnimTooBig
	}
	return nil
}

// ---- GIF ----

// decodeGIFAnim decodes an animated GIF with image/gif once gifFrameCost,
// which reads only the block structure, has found its frames within budget.
func decodeGIFAnim(data []byte) (*Anim, error) {
	n, cost, ok := gifFrameCost(data)
	if !ok || n < 2 {
		return nil, nil // a still GIF, or one image/gif rejects anyway
	}
	if cost > maxAnimBytes {
		return nil, nil
	}
	g, err := gif.DecodeAll(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	w, h := g.Config.Width, g.Config.Height
	if w == 0 || h == 0 {
		w, h = g.Image[0].Rect.Max.X, g.Image[0].Rect.Max.Y
	}
	if err := animBudget(w, h, 0); err != nil {
		return nil, err
	}
	a := &Anim{W: w, H: h}
	switch {
	case g.LoopCount == 0:
		a.Loops = 0
	case g.LoopCount < 0:
		a.Loops = 1
	default:
		a.Loops = g.LoopCount + 1
	}
	for i, m := range g.Image {
		f := Frame{Img: toNRGBA(m), Blend: true, Delay: frameDelay(time.Duration(g.Delay[i]) * 10 * time.Millisecond)}
		f.Img.Rect = f.Img.Rect.Add(m.Rect.Min) // toNRGBA puts it at the origin
		switch g.Disposal[i] {
		case gif.DisposalBackground:
			f.Dispose = DisposeBackground
		case gif.DisposalPrevious:
			f.Dispose = DisposePrevious
		}
		a.Frames = append(a.Frames, f)
	}
	return a, nil
}

// gifFrameCost walks the blocks of a GIF (without decompressing anything)
// and returns its number of frames and their total frameCost. ok is false
// for a GIF too damaged to walk.
func gifFrameCost(b []byte) (n int, cost int64, ok bool) {
	if len(b) < 13 {
		return 0, 0, false
	}
	p := 13
	if b[10]&0x80 != 0 { // global colour table
		p += 3 << (b[10]&7 + 1)
	}
	// skipSubBlocks moves p past a chain of sub-blocks ending in a 0 length.
	skipSubBlocks := func() bool {
		for p < len(b) {
			l := int(b[p])
			p += 1 + l
			if l == 0 {
				return true
			}
		}
		return false
	}
	for p < len(b) {
		switch b[p] {
		case 0x21: // extension: label, then sub-blocks
			p += 2
			if !skipSubBlocks() {
				return n, cost, false
			}
		case 0x2c: // image descriptor
			if p+10 > len(b) {
				return n, cost, false
			}
			w := int(binary.LittleEndian.Uint16(b[p+5:]))
			h := int(binary.LittleEndian.Uint16(b[p+7:]))
			packed := b[p+9]
			p += 10
			if packed&0x80 != 0 { // local colour table
				p += 3 << (packed&7 + 1)
			}
			p++ // LZW minimum code size
			if !skipSubBlocks() {
				return n, cost, false
			}
			n++
			cost += frameCost(w, h)
		case 0x3b: // trailer
			return n, cost, true
		default:
			return n, cost, false
		}
	}
	return n, cost, n > 0 // no trailer: image/gif accepts that
}

// ---- WebP ----

// webpChunk is a RIFF chunk: its FourCC and payload.
type webpChunk struct {
	id   string
	data []byte
}

// riffChunks splits a RIFF payload into its chunks (padded to even sizes).
func riffChunks(b []byte) ([]webpChunk, error) {
	var out []webpChunk
	for len(b) >= 8 {
		n := binary.LittleEndian.Uint32(b[4:8])
		if uint64(n) > uint64(len(b)-8) {
			return nil, errors.New("webp: chunk past the end of the file")
		}
		out = append(out, webpChunk{string(b[:4]), b[8 : 8+n]})
		b = b[8+n:]
		if n&1 == 1 && len(b) > 0 {
			b = b[1:]
		}
	}
	return out, nil
}

// decodeWebPAnim decodes a WebP whose VP8X header has the animation flag:
// an ANIM chunk (loop count) and ANMF chunks, each a frame with its own
// ALPH+VP8 or VP8L bitstream. Each frame is decoded by x/image/webp from a
// small WebP file of its own (wrapWebPFrame). The ANIM background colour is
// ignored, as browsers and libwebp do: the canvas starts transparent.
func decodeWebPAnim(data []byte) (*Anim, error) {
	chunks, err := riffChunks(data[12:])
	if err != nil || len(chunks) == 0 || chunks[0].id != "VP8X" || len(chunks[0].data) < 10 {
		return nil, nil // not an extended WebP: the still path decides
	}
	x := chunks[0].data
	if x[0]&0x02 == 0 {
		return nil, nil // not animated
	}
	a := &Anim{W: 1 + int(u24(x[4:])), H: 1 + int(u24(x[7:])), Orient: exifOrientation("webp", data)}
	type pending struct {
		f    Frame
		w, h int
		data []byte
	}
	var frames []pending
	var total int64
	for _, c := range chunks[1:] {
		switch c.id {
		case "ANIM":
			if len(c.data) < 6 {
				return nil, errors.New("webp: short ANIM chunk")
			}
			a.Loops = int(binary.LittleEndian.Uint16(c.data[4:]))
		case "ANMF":
			d := c.data
			if len(d) < 16 {
				return nil, errors.New("webp: short ANMF chunk")
			}
			fx, fy := 2*int(u24(d)), 2*int(u24(d[3:]))
			fw, fh := 1+int(u24(d[6:])), 1+int(u24(d[9:]))
			f := Frame{
				Delay: frameDelay(time.Duration(u24(d[12:])) * time.Millisecond),
				Blend: d[15]&0x02 == 0,
			}
			if d[15]&0x01 != 0 {
				f.Dispose = DisposeBackground
			}
			f.Img = &image.NRGBA{Rect: image.Rect(fx, fy, fx+fw, fy+fh)}
			total += frameCost(fw, fh)
			if err := animBudget(a.W, a.H, total); err != nil {
				if err == errAnimTooBig {
					return nil, nil
				}
				return nil, err
			}
			frames = append(frames, pending{f, fw, fh, d[16:]})
		}
	}
	for i, p := range frames {
		file, err := wrapWebPFrame(p.data, p.w, p.h)
		if err != nil {
			return nil, fmt.Errorf("frame %d: %w", i+1, err)
		}
		m, err := webp.Decode(bytes.NewReader(file))
		if err != nil {
			return nil, fmt.Errorf("frame %d: %w", i+1, err)
		}
		if b := m.Bounds(); b.Dx() != p.w || b.Dy() != p.h {
			return nil, fmt.Errorf("webp: frame %d is %dx%d, not %dx%d", i+1, b.Dx(), b.Dy(), p.w, p.h)
		}
		img := toNRGBA(m)
		img.Rect = p.f.Img.Rect
		p.f.Img = img
		a.Frames = append(a.Frames, p.f)
	}
	return a, nil
}

// wrapWebPFrame turns the payload of an ANMF chunk (after its 16-byte
// header) into a standalone WebP file of w×h: VP8L as is, VP8 as is, or
// ALPH+VP8 behind a VP8X header that announces the alpha.
func wrapWebPFrame(payload []byte, w, h int) ([]byte, error) {
	chunks, err := riffChunks(payload)
	if err != nil {
		return nil, err
	}
	var alph, bits *webpChunk
	for i := range chunks {
		switch c := &chunks[i]; c.id {
		case "ALPH":
			alph = c
		case "VP8 ", "VP8L":
			bits = c
		}
	}
	if bits == nil {
		return nil, errors.New("webp: frame without image data")
	}
	var body bytes.Buffer
	if alph != nil && bits.id == "VP8 " {
		x := make([]byte, 10)
		x[0] = 0x10 // alpha
		put24(x[4:], uint32(w-1))
		put24(x[7:], uint32(h-1))
		writeRIFFChunk(&body, "VP8X", x)
		writeRIFFChunk(&body, "ALPH", alph.data)
	}
	writeRIFFChunk(&body, bits.id, bits.data)
	var out bytes.Buffer
	out.WriteString("RIFF")
	binary.Write(&out, binary.LittleEndian, uint32(4+body.Len()))
	out.WriteString("WEBP")
	out.Write(body.Bytes())
	return out.Bytes(), nil
}

// writeRIFFChunk writes a RIFF chunk: FourCC, little-endian length, data,
// padded to an even size.
func writeRIFFChunk(w *bytes.Buffer, id string, data []byte) {
	w.WriteString(id)
	binary.Write(w, binary.LittleEndian, uint32(len(data)))
	w.Write(data)
	if len(data)&1 == 1 {
		w.WriteByte(0)
	}
}

func u24(b []byte) uint32 { return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 }

func put24(b []byte, v uint32) { b[0], b[1], b[2] = byte(v), byte(v>>8), byte(v>>16) }

// ---- APNG ----

var pngSig = []byte("\x89PNG\r\n\x1a\n")

// decodeAPNG decodes a PNG with an acTL chunk. Each frame (fcTL followed
// by IDAT or fdAT data) is decoded by image/png from a small PNG of its
// own: the IHDR with the frame's size, PLTE and tRNS, and its data. When
// no fcTL comes before the IDAT, the IDAT image is a default image that is
// not part of the animation.
func decodeAPNG(data []byte) (*Anim, error) {
	type pngChunk struct {
		id   string
		data []byte
	}
	var chunks []pngChunk
	for b := data[len(pngSig):]; len(b) >= 12; {
		n := binary.BigEndian.Uint32(b)
		if uint64(n) > uint64(len(b)-12) {
			break // damaged tail: use what came before
		}
		c := pngChunk{string(b[4:8]), b[8 : 8+n]}
		chunks = append(chunks, c)
		b = b[12+n:]
		if c.id == "IEND" {
			break
		}
	}
	if len(chunks) == 0 || chunks[0].id != "IHDR" || len(chunks[0].data) != 13 {
		return nil, nil
	}
	ihdr := chunks[0].data
	a := &Anim{W: int(binary.BigEndian.Uint32(ihdr)), H: int(binary.BigEndian.Uint32(ihdr[4:]))}
	animated := false
	var shared [][]byte // PLTE and tRNS chunks, as written
	type pending struct {
		f     Frame
		w, h  int
		image [][]byte // IDAT / fdAT payloads (fdAT without its sequence number)
	}
	var frames []*pending
	var cur *pending
	var total int64
	for _, c := range chunks[1:] {
		switch c.id {
		case "acTL":
			if len(c.data) != 8 {
				return nil, errors.New("png: bad acTL chunk")
			}
			animated = true
			a.Loops = int(binary.BigEndian.Uint32(c.data[4:]))
		case "PLTE", "tRNS":
			var buf bytes.Buffer
			writePNGChunk(&buf, c.id, c.data)
			shared = append(shared, buf.Bytes())
		case "fcTL":
			d := c.data
			if len(d) != 26 {
				return nil, errors.New("png: bad fcTL chunk")
			}
			w, h := int(binary.BigEndian.Uint32(d[4:])), int(binary.BigEndian.Uint32(d[8:]))
			x, y := int(binary.BigEndian.Uint32(d[12:])), int(binary.BigEndian.Uint32(d[16:]))
			num, den := binary.BigEndian.Uint16(d[20:]), binary.BigEndian.Uint16(d[22:])
			if den == 0 {
				den = 100
			}
			if w <= 0 || h <= 0 || x < 0 || y < 0 || x > a.W || y > a.H {
				return nil, errors.New("png: bad fcTL frame region")
			}
			f := Frame{
				Img:   &image.NRGBA{Rect: image.Rect(x, y, x+w, y+h)},
				Delay: frameDelay(time.Duration(num) * time.Second / time.Duration(den)),
				Blend: d[25] == 1,
			}
			switch d[24] {
			case 1:
				f.Dispose = DisposeBackground
			case 2:
				f.Dispose = DisposePrevious
				if len(frames) == 0 {
					f.Dispose = DisposeBackground // the spec's rule for the first frame
				}
			}
			total += frameCost(w, h)
			if err := animBudget(a.W, a.H, total); err != nil {
				if err == errAnimTooBig {
					return nil, nil
				}
				return nil, err
			}
			cur = &pending{f: f, w: w, h: h}
			frames = append(frames, cur)
		case "IDAT":
			if cur != nil {
				cur.image = append(cur.image, c.data)
			}
		case "fdAT":
			if cur != nil && len(c.data) >= 4 {
				cur.image = append(cur.image, c.data[4:])
			}
		}
		if c.id == "IDAT" && cur == nil {
			// The default image is not a frame; later fcTLs start frames.
			cur = &pending{}
		}
	}
	if !animated {
		return nil, nil
	}
	for i, p := range frames {
		var file bytes.Buffer
		file.Write(pngSig)
		h := bytes.Clone(ihdr)
		binary.BigEndian.PutUint32(h, uint32(p.w))
		binary.BigEndian.PutUint32(h[4:], uint32(p.h))
		writePNGChunk(&file, "IHDR", h)
		for _, s := range shared {
			file.Write(s)
		}
		writePNGChunk(&file, "IDAT", bytes.Join(p.image, nil))
		writePNGChunk(&file, "IEND", nil)
		m, err := png.Decode(&file)
		if err != nil {
			return nil, fmt.Errorf("frame %d: %w", i+1, err)
		}
		img := toNRGBA(m)
		img.Rect = p.f.Img.Rect
		p.f.Img = img
		a.Frames = append(a.Frames, p.f)
	}
	return a, nil
}

// writePNGChunk writes a PNG chunk: big-endian length, type, data, CRC.
func writePNGChunk(w *bytes.Buffer, id string, data []byte) {
	binary.Write(w, binary.BigEndian, uint32(len(data)))
	w.WriteString(id)
	w.Write(data)
	crc := crc32.NewIEEE()
	crc.Write([]byte(id))
	crc.Write(data)
	binary.Write(w, binary.BigEndian, crc.Sum32())
}
