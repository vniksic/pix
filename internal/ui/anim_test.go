package ui

import (
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"

	"pix/internal/imgload"
	"pix/internal/scan"
)

// animViewer builds a viewer over an animated GIF (4×2, three frames of
// 20ms, filled red, green, blue) and a still 6×3 PNG, showing the GIF.
func animViewer(t *testing.T) *viewer {
	t.Helper()
	ta := test.NewTempApp(t)
	a := &loopApp{App: ta, d: &loopDriver{Driver: ta.Driver()}}
	fyne.SetCurrentApp(a)
	dir := t.TempDir()

	pal := color.Palette{color.NRGBA{255, 0, 0, 255}, color.NRGBA{0, 255, 0, 255}, color.NRGBA{0, 0, 255, 255}}
	g := &gif.GIF{LoopCount: 0, Config: image.Config{ColorModel: pal, Width: 4, Height: 2}}
	for i := range 3 {
		m := image.NewPaletted(image.Rect(0, 0, 4, 2), pal)
		for j := range m.Pix {
			m.Pix[j] = uint8(i)
		}
		g.Image = append(g.Image, m)
		g.Delay = append(g.Delay, 2)
	}
	write := func(name string, enc func(f *os.File) error) scan.Entry {
		path := filepath.Join(dir, name)
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := enc(f); err != nil {
			t.Fatal(err)
		}
		f.Close()
		return scan.Entry{Path: path, Name: name, Label: name}
	}
	entries := []scan.Entry{
		write("anim.gif", func(f *os.File) error { return gif.EncodeAll(f, g) }),
		write("still.png", func(f *os.File) error { return png.Encode(f, image.NewNRGBA(image.Rect(0, 0, 6, 3))) }),
	}
	u := &viewer{
		opts:     Options{Target: scan.Target{Root: dir}},
		app:      a,
		win:      a.NewWindow("pix"),
		loader:   imgload.NewLoader(2, 1),
		entries:  entries,
		marks:    map[string]bool{},
		copied:   map[string]bool{},
		trashing: map[string]bool{},
		rots:     map[string]int{},
		gone:     map[string]bool{},
	}
	u.build()
	u.win.Resize(fyne.NewSize(1000, 800))
	u.show(0)
	pump(u)
	return u
}

// runQueued waits up to timeout for callbacks queued by goroutines (the
// animation's) and runs them; it reports whether there were any.
func runQueued(u *viewer, timeout time.Duration) bool {
	d := u.app.(*loopApp).d
	for end := time.Now().Add(timeout); time.Now().Before(end); time.Sleep(time.Millisecond) {
		d.mu.Lock()
		q := d.q
		d.q = nil
		d.mu.Unlock()
		if len(q) > 0 {
			for _, f := range q {
				f()
			}
			return true
		}
	}
	return false
}

func TestAnimationPlays(t *testing.T) {
	u := animViewer(t)
	shownColor := func() color.NRGBA { return u.vp.img.NRGBAAt(0, 0) }
	if u.vp.img == nil || u.animStop == nil {
		t.Fatalf("setup: image %v, playing %v", u.vp.img != nil, u.animStop != nil)
	}
	if c := shownColor(); c.R != 255 {
		t.Fatalf("first frame %v, want red", c)
	}

	// Zoom and pan; frames must leave the view alone.
	v := &u.vp.view
	v.ZoomBy(3, 10, 10)
	v.Pan(7, 5)
	want := *v

	for i, wantG := range []uint8{255, 0, 0} { // green, blue, then red again
		if !runQueued(u, 2*time.Second) {
			t.Fatalf("frame %d never came", i+1)
		}
		if c := shownColor(); c.G != wantG || (i == 1 && c.B != 255) || (i == 2 && c.R != 255) {
			t.Errorf("frame %d: %v", i+1, c)
		}
		if *v != want {
			t.Errorf("frame %d changed the view: %+v, want %+v", i+1, *v, want)
		}
	}

	// Paging to the still image stops the playback, even for a frame whose
	// callback is already queued: hold one back until the still is shown.
	d := u.app.(*loopApp).d
	var held []func()
	for end := time.Now().Add(2 * time.Second); len(held) == 0 && time.Now().Before(end); time.Sleep(time.Millisecond) {
		d.mu.Lock()
		held, d.q = d.q, nil
		d.mu.Unlock()
	}
	if len(held) == 0 {
		t.Fatal("no frame came to hold back")
	}
	u.show(1)
	pump(u)
	if u.animStop != nil {
		t.Error("still playing after paging away")
	}
	img := u.vp.img
	for _, f := range held {
		f()
	}
	// Other timers queue callbacks too; none may bring a frame back.
	for end := time.Now().Add(300 * time.Millisecond); time.Now().Before(end); {
		runQueued(u, 10*time.Millisecond)
	}
	if u.vp.img != img || img.Bounds().Dx() != 6 {
		t.Errorf("an animation frame replaced the still image")
	}
}
