// Package ui is the Fyne front end of pix: window, viewport, sidebar,
// status bar, key and mouse handling.
package ui

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"image/color"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"pix/internal/clipboard"
	"pix/internal/fileops"
	"pix/internal/hypr"
	"pix/internal/imgload"
	"pix/internal/scan"
)

// Options configures Run.
type Options struct {
	// Target is what to show (scan.Prepare). The viewer scans it in the
	// background; Target.File is shown at once. Target.Root is watched
	// (with scan.WatchTree when Target.Recursive); ad-hoc lists are not.
	Target     scan.Target
	Fullscreen bool // start fullscreen
	Sidebar    bool // sidebar visible at start
	Loader     *imgload.Loader
	Since      string    // --since's AGE as typed ("1d"), for the status line ("" = no age filter)
	OutDir     string    // -out: where Enter and quitting copy marked files ("" = nowhere)
	Stdout     io.Writer // receives the marked paths when Run ends (default os.Stdout)
}

const (
	loadingDelay = 150 * time.Millisecond  // keep the old image this long before showing "loading…"
	flashTime    = 2 * time.Second         // how long transient status messages stay
	deleteWindow = 1500 * time.Millisecond // a second Delete within this trashes the file

	hyprRetries    = 5                      // Hyprland fullscreen retries while our window is not mapped yet
	hyprRetryDelay = 100 * time.Millisecond // pause between those retries
)

var (
	shortcutCopyPath = &desktop.CustomShortcut{KeyName: fyne.KeyC, Modifier: fyne.KeyModifierControl | fyne.KeyModifierShift}
	shortcutCtrlC    = &desktop.CustomShortcut{KeyName: fyne.KeyC, Modifier: fyne.KeyModifierControl}
	shortcutCopyFull = &desktop.CustomShortcut{KeyName: fyne.KeyC, Modifier: fyne.KeyModifierControl | fyne.KeyModifierAlt}
)

type viewer struct {
	opts   Options
	app    fyne.App
	win    fyne.Window
	loader *imgload.Loader

	entries []scan.Entry
	idx     int

	vp      *viewport
	help    *helpOverlay // the key list over the viewport (? and F1)
	list    *sideList
	sidebar *fyne.Container
	root    *fyne.Container
	right   *fyne.Container // viewport with the status bar below it
	status  *widget.Label

	sidebarOn  bool // windowed-mode preference
	fsSidebar  bool // sidebar shown while fullscreen (reset on entering)
	fullscreen bool
	statusOff  bool // status bar hidden by an explicit 1:1 in fullscreen; cleared by Fit and by (un)fullscreening
	helpClosed bool // the key press in progress closed the help (see helpPress)
	loadToken  uint64
	loading    bool
	loadSlow   bool // loading has taken longer than loadingDelay
	loadErr    error
	taken      time.Time // when the shown picture was taken (zero if unknown)
	rawFormat  string    // the shown picture is the preview in a raw file of this format ("" if not raw)
	renderedAt time.Time // when the current image (or its error) was put on screen
	// Paging is gated on display (see gateStep): a next/previous step that
	// comes too early is kept as pendStep (±1, 0 = none) and run by a timer
	// once the image has been shown for minDwell. pendSeq numbers those
	// timers; bumping it cancels the armed one.
	pendStep   int
	pendSeq    uint64
	lastDir    int // direction of the last step taken (±1), steers prefetch
	flash      string
	flashToken uint64
	stopWatch  func()
	quitting   bool

	// scanSeq numbers scans as they start (the first one, then `r` and
	// the watcher); applyEntries ignores snapshots of all but the latest,
	// and starting one cancels the one before (scanCancel).
	scanSeq    uint64
	scanCancel context.CancelFunc
	scanning   bool // the playlist is still being filled in
	// gone holds the files trashed or deleted since the latest scan
	// started: it may have listed them before they went.
	gone map[string]bool
	// pinned is the file named on the command line: kept in the playlist
	// while it exists even if List would leave it out (hidden, unsniffable).
	pinned  string
	twoLine bool // sidebar rows have room for a directory part

	// copies counts clipboard hand-offs in flight; Run waits for them so
	// quitting right after Ctrl+C does not cut the data off mid-pipe.
	copies sync.WaitGroup
	// copyMu guards copyPending and copyBusy: copies run one at a time on
	// one goroutine, newest request first, so the last press wins.
	copyMu      sync.Mutex
	copyPending *copyJob
	copyBusy    bool

	// Marks. markMu guards marks and copied: the copy-out, trash and delete
	// goroutines update them, and Run reads them after the event loop.
	markMu  sync.Mutex
	marks   map[string]bool // marked paths
	copied  map[string]bool // marked paths already copied to OutDir
	nMarked int             // marked entries in the playlist
	outBusy bool            // a copy to OutDir is running
	// bg counts copy-out, trash and delete goroutines; Run waits for them.
	bg sync.WaitGroup
	// final is the playlist (paths, in order) when the window closed, for
	// the exit copy and the list printed to stdout; finalRots the rotations
	// the exit copy stores (copyRots).
	final     []string
	finalRots map[string]int
	// errOut receives the exit copy summary (nil: os.Stderr).
	errOut io.Writer

	// Pending Delete: a second press on the same file within deleteWindow
	// trashes it. trashing holds paths being trashed or deleted. delDown
	// says a physical Delete press is under way: keyDown saw it and its
	// typedKey has not come yet (see keyDown).
	delPath   string
	delAt     time.Time
	delPrompt string
	delDown   bool
	trashing  map[string]bool
	// confirm is the Shift+Delete dialog while it is open (nil otherwise).
	// The key handlers then only feed it (see confirmKey). confirmClosed:
	// the key press in progress closed it, so its auto-repeat is ignored.
	confirm       *confirmBox
	confirmClosed bool

	// rots remembers, for this session only, the rotation the user chose
	// with [ / ] for each photo, by absolute path (see rotationFor). Never
	// reset by rescans; an entry is dropped when its file is trashed or
	// deleted.
	rots map[string]int

	// animStop is closed to end the playback of the animation shown (see
	// startAnim); nil when none plays.
	animStop chan struct{}

	reqMu      sync.Mutex // guards reqPending and reqBusy (shared with the load goroutine)
	reqPending *loadReq
	reqBusy    bool

	// Window fullscreen (see setWindowFullscreen). u.fullscreen is the only
	// fullscreen flag pix reads; Fyne's stays false on the Hyprland path.
	hypr       bool          // fullscreen through Hyprland's IPC (Wayland under Hyprland)
	mapped     bool          // the first frame was drawn, so Hyprland can see the window
	fyneFS     bool          // the window was last put in fullscreen through Fyne
	hyprLogged bool          // an IPC failure has been logged
	fsSeq      atomic.Uint64 // numbers window fullscreen requests; stale ones give up
	fsMu       sync.Mutex    // one IPC exchange at a time
}

// Run builds the Fyne app and blocks until the window closes.
func Run(opts Options) error {
	if opts.Loader == nil {
		return fmt.Errorf("ui: no loader")
	}
	a := app.NewWithID("pix.viewer")
	a.Settings().SetTheme(darkTheme{theme.DefaultTheme()})

	u := &viewer{
		opts:      opts,
		app:       a,
		win:       a.NewWindow("pix"),
		loader:    opts.Loader,
		sidebarOn: opts.Sidebar,
		marks:     make(map[string]bool),
		copied:    make(map[string]bool),
		trashing:  make(map[string]bool),
		rots:      make(map[string]int),
		gone:      make(map[string]bool),
		lastDir:   1,
		scanning:  true,
	}
	if t := opts.Target; t.File != "" {
		// Shown before anything else is read; the scan sorts the rest in
		// around it.
		u.pinned = t.File
		u.entries = withPinned(nil, t.File, t.Root, t.Sort, t.Since)
	}
	u.build()
	u.hypr = onWayland && hypr.Available()
	u.vp.onFirstFrame = func() {
		u.mapped = true
		if u.fullscreen && u.hypr && !u.quitting {
			u.setWindowFullscreen(true) // -fullscreen: deferred until now
		}
	}

	u.win.Resize(fyne.NewSize(1200, 800))
	if opts.Fullscreen {
		u.setFullscreen(true)
	}
	if len(u.entries) > 0 {
		u.show(0)
	} else {
		u.showNone() // "scanning…" until the first snapshot
	}
	u.startScan(func(ctx context.Context, emit func([]scan.Entry, bool)) error {
		scan.Scan(ctx, opts.Target, emit)
		return nil
	})

	if root := opts.Target.Root; root != "" {
		watch := scan.Watch
		if opts.Target.Recursive {
			watch = scan.WatchTree
		}
		stop, err := watch(root, func() { fyne.Do(u.rescan) })
		if err != nil {
			log.Printf("pix: watching %s: %v", root, err)
		} else {
			u.stopWatch = stop
		}
	}
	u.win.SetOnClosed(func() {
		// Every way out (q, Escape, closing the window) comes here, on the
		// main goroutine, while the loop still runs. From now on callbacks
		// leave the viewer state alone (they check quitting), so Run can
		// read it once the loop is over.
		u.quitting = true
		u.clearPending()
		u.stopAnim()
		u.final = make([]string, len(u.entries))
		for i, e := range u.entries {
			u.final[i] = e.Path
		}
		u.finalRots = u.copyRots()
		if u.stopWatch != nil {
			u.stopWatch()
		}
		u.scanCancel() // not waited for: a slow mount must not hold up quitting
	})

	u.vp.onResized = u.repaintAfterResize
	u.win.ShowAndRun()
	u.copies.Wait()
	u.bg.Wait()
	return u.finish()
}

// finish runs after the event loop: it copies marked files not yet copied
// to OutDir (if set; one summary line on stderr), then prints every marked
// path, in playlist order, to Stdout. Nothing else in pix writes there, so
// the output can be piped. A failed copy is returned as the error.
func (u *viewer) finish() error {
	u.markMu.Lock()
	var marked, pending []string
	for _, p := range u.final {
		if u.marks[p] {
			marked = append(marked, p)
			if !u.copied[p] {
				pending = append(pending, p)
			}
		}
	}
	u.markMu.Unlock()

	var err error
	if dir := u.opts.OutDir; dir != "" && len(pending) > 0 {
		rot := func(p string) int { return u.finalRots[p] }
		msg, failed := copySummary(fileops.CopyAll(pending, dir, rot), dir)
		if failed {
			err = errors.New(msg)
		} else {
			errOut := u.errOut
			if errOut == nil {
				errOut = os.Stderr
			}
			fmt.Fprintln(errOut, "pix: "+msg)
		}
	}

	out := u.opts.Stdout
	if out == nil {
		out = os.Stdout
	}
	w := bufio.NewWriter(out)
	for _, p := range marked {
		fmt.Fprintln(w, p)
	}
	if ferr := w.Flush(); ferr != nil && err == nil {
		err = fmt.Errorf("printing marked files: %w", ferr)
	}
	return err
}

func (u *viewer) build() {
	u.vp = newViewport()
	u.vp.onChange = u.viewChanged
	u.vp.onOne = u.explicitOne
	u.vp.onKey = u.typedKey
	u.vp.onKeyDown = u.keyDown
	u.vp.onRune = u.typedRune
	u.vp.onShortcut = u.typedShortcut
	u.vp.focusSelf = u.focusViewport
	u.vp.onFocusOff = func() {
		// If focus went nowhere (click on the status bar, say), take it back
		// so Tab keeps reaching us instead of moving focus.
		fyne.Do(func() {
			if u.win.Canvas().Focused() == nil && !u.quitting {
				u.focusViewport()
			}
		})
	}

	// Two-line rows when directory parts can show up: always in a recursive
	// listing (new subdirectories may appear); an ad-hoc list switches to
	// them when its scan finds some (see applyEntries).
	t := u.opts.Target
	u.twoLine = t.Root != "" && t.Recursive
	u.list = u.newList()

	u.status = widget.NewLabel("")
	u.status.SizeName = theme.SizeNameCaptionText
	u.status.Truncation = fyne.TextTruncateEllipsis

	u.help = newHelpOverlay(helpText())
	u.help.onDown = func() {
		u.setHelp(false)
		u.focusViewport()
	}

	u.sidebar = container.New(fixedWidth(sidebarWidth), u.list)
	// The help lies over the viewport only, so the status bar stays visible.
	u.right = container.NewBorder(nil, u.status, nil, nil, container.NewStack(u.vp, u.help))
	u.root = container.NewBorder(nil, nil, u.sidebar, nil, u.right)
	u.win.SetContent(u.root)
	u.applySidebar()

	c := u.win.Canvas()
	// Canvas-level fallbacks for when nothing is focused.
	c.SetOnTypedKey(func(e *fyne.KeyEvent) { u.typedKey(e); u.focusViewport() })
	c.SetOnTypedRune(func(r rune) { u.typedRune(r); u.focusViewport() })
	if dc, ok := c.(desktop.Canvas); ok {
		dc.SetOnKeyDown(u.keyDown)
	}
	// Ctrl+C arrives as fyne.ShortcutCopy from the GLFW driver; register the
	// desktop.CustomShortcut form too in case another driver reports that.
	c.AddShortcut(&fyne.ShortcutCopy{}, u.typedShortcut)
	// Shift+Delete arrives as fyne.ShortcutCut{Secondary: true}. Shortcuts
	// match by name, so Ctrl+X comes here too; typedShortcut tells them apart.
	c.AddShortcut(&fyne.ShortcutCut{}, u.typedShortcut)
	c.AddShortcut(shortcutCtrlC, u.typedShortcut)
	c.AddShortcut(shortcutCopyPath, u.typedShortcut)
	c.AddShortcut(shortcutCopyFull, u.typedShortcut)
	u.focusViewport()
}

// newList makes the sidebar list, with two-line rows if u.twoLine.
func (u *viewer) newList() *sideList {
	label := func(id int) string {
		if id >= 0 && id < len(u.entries) {
			return u.entries[id].Label
		}
		return ""
	}
	l := newSideList(func() int { return len(u.entries) }, label, u.isMarkedAt, u.twoLine)
	l.onKey = u.typedKey
	l.onKeyDown = u.keyDown
	l.onRune = u.typedRune
	l.onShortcut = u.typedShortcut
	l.OnSelected = func(id int) {
		u.setHelp(false) // a click in the list means: back to the pictures
		if id != u.idx {
			u.jump(id)
		}
		// Give keyboard focus back to the viewport after a click.
		u.focusViewport()
	}
	return l
}

// useTwoLines switches the sidebar to two-line rows once the playlist has
// a label with a directory part. A row's height is fixed by its template,
// so that takes a new list widget.
func (u *viewer) useTwoLines() bool {
	if u.twoLine || !hasDirParts(len(u.entries), func(i int) string { return u.entries[i].Label }) {
		return false
	}
	u.twoLine = true
	u.list = u.newList()
	u.sidebar.Objects = []fyne.CanvasObject{u.list}
	u.sidebar.Refresh()
	return true
}

// resizeRepaints are how long after a window resize the viewport is painted
// once more for nothing. Hyprland tiles a new window right after mapping it
// and then keeps showing the frame from before the resize, stretched to
// the tile: the frame painted right after the resize is swapped and
// acknowledged but never shown, only the next one is (Fyne 2.8, Wayland).
// Two spare frames shortly after each resize end the stretch inside the
// open animation; in steady state a resize costs those two frames and
// nothing else.
var resizeRepaints = []time.Duration{40 * time.Millisecond, 120 * time.Millisecond}

// repaintAfterResize schedules resizeRepaints after the viewport changed
// size (viewport.onResized).
func (u *viewer) repaintAfterResize() {
	go func() {
		start := time.Now()
		for _, d := range resizeRepaints {
			time.Sleep(time.Until(start.Add(d)))
			fyne.Do(func() {
				if !u.quitting {
					u.win.Canvas().Refresh(u.vp)
				}
			})
		}
	}()
}

// setHelp shows or hides the key list. Fyne registers an object with a
// canvas only when the painter walks it, and it never walks a hidden one:
// the overlay starts hidden, so Show alone refreshes into the void and the
// window is not repainted until something else is (the mouse entering the
// viewport, say). Asking the window's canvas directly repaints now. The
// headless test driver repaints on every capture, so it cannot tell.
func (u *viewer) setHelp(show bool) {
	if show == u.help.Visible() {
		return
	}
	if show {
		u.help.Show()
	} else {
		u.help.Hide()
	}
	u.win.Canvas().Refresh(u.help)
}

func (u *viewer) focusViewport() {
	// Not while the dialog is open: its overlay owns focus then, and keys
	// reach us through the canvas fallbacks anyway. Its callback refocuses.
	if u.quitting || u.confirm != nil {
		return
	}
	if c := u.win.Canvas(); c.Focused() != fyne.Focusable(u.vp) {
		c.Focus(u.vp)
	}
}

// ---- navigation ----

func (u *viewer) show(i int) {
	if len(u.entries) == 0 {
		return
	}
	i = max(0, min(i, len(u.entries)-1))
	u.idx = i
	e := u.entries[i]
	u.win.SetTitle(e.Label)
	u.syncList()
	u.stopAnim()

	u.loadToken++
	tok := u.loadToken
	u.loading, u.loadSlow = true, false
	u.loadErr = nil
	u.updateStatus()

	// One Prefetch call: the loader decodes its paths in the order given,
	// ahead of anything queued earlier, so i+dir is decoded first.
	var pre []string
	for _, j := range prefetchOrder(i, len(u.entries), u.lastDir) {
		pre = append(pre, u.entries[j].Path)
	}
	u.requestLoad(&loadReq{tok: tok, entry: e, prefetch: pre})
	time.AfterFunc(loadingDelay, func() {
		fyne.Do(func() {
			if tok == u.loadToken && u.loading {
				u.loadSlow = true
				u.vp.SetMessage("loading " + e.Label + " …")
				u.updateStatus()
			}
		})
	})
}

// loadReq asks the load goroutine to decode one entry.
type loadReq struct {
	tok      uint64
	entry    scan.Entry
	prefetch []string
}

// requestLoad hands r to the single load goroutine. Requests coalesce: if
// several arrive while one decodes, only the newest is decoded next. Key
// paging is gated on display (step), so this is only a safety net for
// jumps (Home/End, sidebar clicks, rescans).
func (u *viewer) requestLoad(r *loadReq) {
	u.reqMu.Lock()
	u.reqPending = r
	if u.reqBusy {
		u.reqMu.Unlock()
		return
	}
	u.reqBusy = true
	u.reqMu.Unlock()
	go u.loadLoop()
}

func (u *viewer) loadLoop() {
	for {
		u.reqMu.Lock()
		r := u.reqPending
		u.reqPending = nil
		if r == nil {
			u.reqBusy = false
			u.reqMu.Unlock()
			return
		}
		u.reqMu.Unlock()

		e := r.entry
		img, meta, err := u.loader.GetMeta(e.Path)
		if err == nil && img == nil {
			err = errors.New("no image")
		}
		opaque := err == nil && img.Opaque()

		u.reqMu.Lock()
		superseded := u.reqPending != nil
		u.reqMu.Unlock()
		if !superseded {
			// Prefetch only after the current image, so it never waits behind them.
			u.loader.Prefetch(r.prefetch...)
		}
		fyne.Do(func() {
			if r.tok != u.loadToken {
				return
			}
			u.loading, u.loadSlow = false, false
			u.renderedAt = time.Now()
			if err != nil {
				u.loadErr = err
				u.taken, u.rawFormat = time.Time{}, ""
				u.vp.SetMessage("cannot show " + e.Label + ": " + err.Error())
			} else {
				u.taken, u.rawFormat = meta.Taken, meta.Raw
				u.vp.SetImage(img, opaque)
				// After SetImage's lock logic, so a remembered rotation
				// overrides the one the lock carried over.
				v := &u.vp.view
				u.vp.SetRot(rotationFor(u.rots, e.Path, v.Locked, v.Rot))
				if meta.Anim != nil {
					u.startAnim(meta.Anim)
				}
			}
			u.updateStatus()
			// Also after an error, so a broken file does not stall a held key.
			u.schedulePending()
		})
	}
}

// startAnim plays a on the viewport, whose image is a's first frame, until
// stopAnim. Each frame is composed on a goroutine of its own while the one
// before it is on screen, then put up on the main goroutine (SetFrame, which
// keeps the view), and its delay counts from then. An animation that plays
// a limited number of times stops on its last frame.
func (u *viewer) startAnim(a *imgload.Anim) {
	u.stopAnim()
	stop := make(chan struct{})
	u.animStop = stop
	p := a.Play()
	p.Next() // the first frame, already on screen
	due := time.Now().Add(a.Frames[0].Delay)
	go func() {
		for {
			img, delay, ok := p.Next()
			if !ok {
				return
			}
			opaque := img.Opaque()
			t := time.NewTimer(time.Until(due))
			select {
			case <-stop:
				t.Stop()
				return
			case <-t.C:
			}
			shown := make(chan bool, 1)
			fyne.Do(func() {
				live := u.animStop == stop && !u.quitting
				if live {
					u.vp.SetFrame(img, opaque)
				}
				shown <- live
			})
			if !<-shown {
				return
			}
			due = time.Now().Add(delay)
		}
	}()
}

// stopAnim ends the playback of the animation shown, if any.
func (u *viewer) stopAnim() {
	if u.animStop != nil {
		close(u.animStop)
		u.animStop = nil
	}
}

// syncList selects the current entry in the sidebar and scrolls to it.
func (u *viewer) syncList() {
	u.list.Select(u.idx)
	u.list.ScrollTo(u.idx)
}

// step pages by d (±1) for a next/previous key. Paging is gated on
// display: while the current image is loading, or has been on screen for
// less than minDwell, the step becomes the single pending step (the newest
// direction wins) and runs when the image has been shown long enough. So a
// held key shows every image, each for at least minDwell, while a single
// press on an image already shown is immediate.
func (u *viewer) step(d int) {
	if len(u.entries) == 0 {
		return
	}
	switch gateStep(u.loading, time.Since(u.renderedAt), u.pendStep != 0) {
	case stepNow:
		u.advance(d)
	case stepDefer, stepReplace:
		u.pendStep = d
		u.schedulePending()
	}
}

// advance shows the image d (±1) away from the current one, if any.
func (u *viewer) advance(d int) {
	j := u.idx + d
	if j < 0 || j >= len(u.entries) {
		return
	}
	u.lastDir = d
	u.show(j)
}

// jump shows entry i directly (Home/End, sidebar click). It is not gated
// and drops any pending step.
func (u *viewer) jump(i int) {
	u.clearPending()
	u.show(i)
}

// schedulePending arms the timer that takes the pending step once the
// current image has been on screen for minDwell. While the image is still
// loading it does nothing: the load loop calls it again on rendering.
func (u *viewer) schedulePending() {
	if u.pendStep == 0 || u.loading || u.quitting {
		return
	}
	u.pendSeq++
	seq := u.pendSeq
	time.AfterFunc(dwellLeft(time.Since(u.renderedAt)), func() {
		fyne.Do(func() {
			if seq != u.pendSeq || u.quitting || u.loading || u.pendStep == 0 {
				return // cancelled, or a reload started (its render re-arms)
			}
			d := u.pendStep
			u.pendStep = 0
			u.advance(d)
		})
	})
}

// clearPending drops the pending step and cancels its timer.
func (u *viewer) clearPending() {
	u.pendStep = 0
	u.pendSeq++
}

// ---- scanning ----

// rescan re-reads the directory (or re-stats an ad-hoc list) in the
// background and applies the result. Target.Since, fixed at startup,
// holds for every rescan.
func (u *viewer) rescan() {
	if u.quitting {
		return
	}
	if u.opts.Target.Root != "" {
		u.startScan(u.listRoot)
		return
	}
	if u.scanning {
		return // the list is being read afresh anyway
	}
	old, since := slices.Clone(u.entries), u.opts.Target.Since
	u.startScan(func(ctx context.Context, emit func([]scan.Entry, bool)) error {
		var out []scan.Entry
		for _, e := range old {
			if ctx.Err() != nil {
				return nil
			}
			fi, err := scan.StatSince(e.Path, since)
			if err != nil || fi.IsDir() {
				continue
			}
			e.ModTime, e.Size = fi.ModTime(), fi.Size()
			out = append(out, e)
		}
		emit(out, true)
		return nil
	})
}

// listRoot lists the listing root (Target.Root must be set). It touches
// only u.opts, so it runs on any goroutine.
func (u *viewer) listRoot(ctx context.Context, emit func([]scan.Entry, bool)) error {
	t := u.opts.Target
	if t.Recursive {
		return scan.ScanTree(ctx, t.Root, t.Sort, t.Since, emit)
	}
	return scan.ScanList(ctx, t.Root, t.Sort, t.Since, emit)
}

// startScan cancels the scan in progress, if any, and runs list on a
// goroutine, applying each snapshot it emits. An error from list (an
// unreadable root) is applied as the scan's end.
func (u *viewer) startScan(list func(ctx context.Context, emit func([]scan.Entry, bool)) error) {
	if u.scanCancel != nil {
		u.scanCancel()
	}
	u.scanSeq++
	seq := u.scanSeq
	ctx, cancel := context.WithCancel(context.Background())
	u.scanCancel = cancel
	clear(u.gone)
	pinned, t := u.pinned, u.opts.Target
	go func() {
		defer cancel()
		err := list(ctx, func(entries []scan.Entry, done bool) {
			if t.Root != "" {
				// Here rather than in applyEntries: it may stat the file.
				entries = withPinned(entries, pinned, t.Root, t.Sort, t.Since)
			}
			fyne.Do(func() { u.applyEntries(seq, entries, done, nil) })
		})
		if err != nil {
			fyne.Do(func() { u.applyEntries(seq, nil, true, err) })
		}
	}()
}

// applyEntries installs a snapshot of scan number seq (done: its last),
// keeping the current file selected by path and invalidating cached
// decodes of files that changed. Snapshots of a scan that a newer one
// replaced are dropped. Until done, files of the current playlist that the
// scan has not reached yet stay (see mergeListing); removed files go with
// the last snapshot.
func (u *viewer) applyEntries(seq uint64, entries []scan.Entry, done bool, err error) {
	if u.quitting || seq < u.scanSeq {
		return
	}
	u.scanning = !done
	if err != nil {
		u.flashMsg("rescan: " + err.Error())
		if len(u.entries) == 0 {
			u.showNone()
		}
		return
	}
	if len(u.gone) > 0 {
		entries = slices.DeleteFunc(entries, func(e scan.Entry) bool { return u.gone[e.Path] })
	}
	if !done {
		entries = mergeListing(u.entries, entries, u.opts.Target.Sort)
	}
	curPath := ""
	if u.idx >= 0 && u.idx < len(u.entries) {
		curPath = u.entries[u.idx].Path
	}
	old := make(map[string]scan.Entry, len(u.entries))
	for _, e := range u.entries {
		old[e.Path] = e
	}
	reload := false
	newIdx := -1
	listed := make(map[string]bool, len(entries))
	for i, e := range entries {
		listed[e.Path] = true
		if o, ok := old[e.Path]; ok && (!o.ModTime.Equal(e.ModTime) || o.Size != e.Size) {
			u.loader.Invalidate(e.Path)
			if e.Path == curPath {
				reload = true
			}
		}
		if e.Path == curPath {
			newIdx = i
		}
	}
	// A path that left the listing may later return with other content;
	// drop its cached decode (or error) so that is never shown.
	for p := range old {
		if !listed[p] {
			u.loader.Invalidate(p)
		}
	}
	if newIdx < 0 {
		reload = true
		u.clearPending() // the image it was relative to is gone
		newIdx = max(0, min(u.idx, len(entries)-1))
	}
	u.entries = entries
	u.recountMarks()
	// Reselect (which scrolls the sidebar) only when the current entry
	// moved, so the sidebar can be scrolled while a scan fills it in.
	rebuilt := u.useTwoLines()
	moved := reload || newIdx != u.idx || rebuilt
	if moved {
		u.list.UnselectAll()
	}
	u.list.Refresh()

	if len(entries) == 0 {
		u.showNone()
		return
	}
	if reload {
		u.show(newIdx)
		return
	}
	if moved {
		u.idx = newIdx
		u.syncList()
	}
	u.updateStatus()
}

// mergeListing is a partial listing (sorted) with the entries of the
// current playlist (sorted the same way) that it does not have yet, in
// order. While a rescan runs, files it has not reached keep their place
// instead of vanishing and coming back.
func mergeListing(cur, partial []scan.Entry, sort scan.Sort) []scan.Entry {
	in := make(map[string]bool, len(partial))
	for _, e := range partial {
		in[e.Path] = true
	}
	out := make([]scan.Entry, 0, len(cur)+len(partial))
	i := 0
	for _, e := range cur {
		if in[e.Path] {
			continue
		}
		for i < len(partial) && scan.Compare(partial[i], e, sort) < 0 {
			out = append(out, partial[i])
			i++
		}
		out = append(out, e)
	}
	return append(out, partial[i:]...)
}

// showNone is the empty-playlist state: "no images", or "scanning…" while
// a scan may still find some.
func (u *viewer) showNone() {
	u.clearPending()
	u.stopAnim()
	u.idx = 0
	u.loadToken++
	u.loading, u.loadSlow = false, false
	u.loadErr = nil
	u.win.SetTitle("pix")
	switch {
	case u.scanning:
		u.vp.SetMessage("scanning…")
	case !u.opts.Target.Since.IsZero():
		// "no images" alone would be wrong when older ones were left out.
		u.vp.SetMessage("no images created since " + u.opts.Target.Since.Format("2006-01-02 15:04"))
	default:
		u.vp.SetMessage("no images")
	}
	u.updateStatus()
}

// withPinned returns entries with the file at path inserted at its sorted
// position if it is missing from the listing of root but still exists and
// was not created before since (Target.Since; zero: no limit). Its Label is
// recomputed relative to root, as the listing's are.
func withPinned(entries []scan.Entry, path, root string, sort scan.Sort, since time.Time) []scan.Entry {
	if path == "" || slices.ContainsFunc(entries, func(e scan.Entry) bool { return e.Path == path }) {
		return entries
	}
	fi, err := scan.StatSince(path, since)
	if err != nil || !fi.Mode().IsRegular() {
		return entries
	}
	p := scan.Entry{
		Path:    path,
		Name:    filepath.Base(path),
		Label:   scan.RelLabel(root, path),
		ModTime: fi.ModTime(),
		Size:    fi.Size(),
	}
	if sort == scan.SortDate {
		p.Taken, _ = imgload.Taken(path)
	}
	i := slices.IndexFunc(entries, func(e scan.Entry) bool { return scan.Compare(p, e, sort) < 0 })
	if i < 0 {
		i = len(entries)
	}
	return slices.Insert(entries, i, p)
}

// ---- status bar ----

// viewChanged runs on every viewport state change. A return to Fit (x,
// double-click, or an image change resetting free zoom) brings back a
// status bar hidden by 1:1 in fullscreen.
func (u *viewer) viewChanged() {
	if u.statusOff && u.vp.view.Mode == ModeFit {
		u.statusOff = false
		u.applyStatusBar()
	}
	u.updateStatus()
}

// explicitOne runs when 1:1 is chosen explicitly (z or double-click). In
// fullscreen it hides the status bar so the image gets the whole screen.
// Wheel and +/- zoom never come here, even when they snap to 1:1.
func (u *viewer) explicitOne() {
	if u.fullscreen && !u.statusOff {
		u.statusOff = true
		u.applyStatusBar()
	}
}

// applyStatusBar shows or hides the status bar. The border layout skips a
// hidden bottom object (and its padding), so the viewport takes the space.
func (u *viewer) applyStatusBar() {
	hide := u.fullscreen && u.statusOff
	if hide != u.status.Visible() {
		return
	}
	if hide {
		u.status.Hide()
	} else {
		u.status.Show()
	}
	u.right.Refresh() // re-run the border layout so the viewport resizes
}

func (u *viewer) updateStatus() {
	s := statusInfo{
		Empty:    len(u.entries) == 0,
		Scanning: u.scanning,
		Since:    u.opts.Since,
		Locked:   u.vp.view.Locked,
		NMarked:  u.nMarked,
		Flash:    u.flash,
	}
	if !s.Empty {
		e := u.entries[u.idx]
		s.Label, s.Index, s.Count = e.Label, u.idx, len(u.entries)
		s.Marked = u.isMarked(e.Path)
		s.Loading, s.Slow, s.Err = u.loading, u.loadSlow, u.loadErr
		if img := u.vp.img; img != nil {
			b := img.Bounds()
			s.HasImg, s.W, s.H = true, b.Dx(), b.Dy()
			s.Taken, s.Raw = u.taken, u.rawFormat
			s.Percent, s.Rot = u.vp.view.Percent(), u.vp.view.Rot
		}
	}
	u.setStatus(statusText(s))
}

func (u *viewer) setStatus(s string) {
	if u.status.Text != s {
		u.status.SetText(s)
	}
}

// flashMsg shows a transient message in the status bar.
func (u *viewer) flashMsg(msg string) { u.flashFor(msg, flashTime) }

// flashFor shows a transient message for d.
func (u *viewer) flashFor(msg string, d time.Duration) {
	u.flash = strings.ReplaceAll(msg, "\n", "; ") // joined errors: keep one line
	u.flashToken++
	tok := u.flashToken
	u.updateStatus()
	time.AfterFunc(d, func() {
		fyne.Do(func() {
			if tok == u.flashToken {
				u.flash = ""
				u.updateStatus()
			}
		})
	})
}

// ---- sidebar / fullscreen ----

func (u *viewer) applySidebar() {
	on := u.sidebarOn
	if u.fullscreen {
		on = u.fsSidebar
	}
	if on {
		u.sidebar.Show()
		u.list.ScrollTo(u.idx)
	} else {
		u.sidebar.Hide()
	}
	if u.root != nil {
		u.root.Refresh() // re-run the border layout so the viewport resizes
	}
}

func (u *viewer) toggleSidebar() {
	if u.fullscreen {
		u.fsSidebar = !u.fsSidebar
	} else {
		u.sidebarOn = !u.sidebarOn
	}
	u.applySidebar()
	u.focusViewport()
}

func (u *viewer) setFullscreen(on bool) {
	u.fullscreen = on
	u.fsSidebar = false
	u.statusOff = false
	u.applyStatusBar()
	u.setWindowFullscreen(on)
	if on {
		u.vp.view.SetFit() // keeps an enlarging fit (x) but never starts one
	}
	u.applySidebar()
	u.vp.changed()
}

// setWindowFullscreen puts the window itself in or out of fullscreen.
//
// Fyne fullscreens on the monitor it thinks the window is on, which on
// Wayland is always the primary one (a Wayland window has no global
// position). Under Hyprland we ask the compositor instead, which keeps the
// window on its current monitor; GLFW sees that as an ordinary configure
// and resize. Hyprland can only act on a mapped window, so before the first
// frame this does nothing and the first frame catches up. If the IPC fails,
// Fyne does it after all.
func (u *viewer) setWindowFullscreen(on bool) {
	if !u.hypr || (!on && u.fyneFS) {
		u.fyneFullscreen(on)
		return
	}
	if !u.mapped {
		return
	}
	seq := u.fsSeq.Add(1)
	pid := os.Getpid()
	go func() {
		u.fsMu.Lock()
		defer u.fsMu.Unlock()
		var err error
		for try := 0; ; try++ {
			if u.fsSeq.Load() != seq {
				return // a newer request replaces this one
			}
			err = hypr.SetFullscreen(pid, on)
			if !errors.Is(err, hypr.ErrNoWindow) || try >= hyprRetries {
				break
			}
			time.Sleep(hyprRetryDelay) // window not mapped (or not known) yet
		}
		if err == nil {
			return
		}
		fyne.Do(func() {
			if u.fsSeq.Load() != seq || u.quitting {
				return
			}
			if !u.hyprLogged {
				u.hyprLogged = true
				log.Printf("pix: Hyprland fullscreen failed, falling back to Fyne: %v", err)
			}
			u.fyneFullscreen(on)
		})
	}()
}

func (u *viewer) fyneFullscreen(on bool) {
	u.fyneFS = on
	u.win.SetFullScreen(on)
}

func (u *viewer) quit() {
	u.quitting = true
	u.clearPending()
	u.win.Close()
}

// ---- keys ----

func (u *viewer) typedKey(e *fyne.KeyEvent) {
	if u.confirm != nil {
		u.confirmKey(e.Name)
		return
	}
	if u.confirmClosed {
		return // auto-repeat of the Enter or Escape that closed the dialog
	}
	if e.Name != fyne.KeyDelete && !isModifierKey(e.Name) {
		u.cancelDelete()
	}
	switch e.Name {
	case fyne.KeyDelete:
		// Only once per physical press: auto-repeat comes without a
		// keyDown, so holding Delete never counts as pressing it twice.
		if u.delDown {
			u.delDown = false
			u.deleteKey()
		}
	case fyne.KeyPageDown, fyne.KeySpace, fyne.KeyRight, fyne.KeyDown:
		u.step(1)
	case fyne.KeyPageUp, fyne.KeyBackspace, fyne.KeyLeft, fyne.KeyUp:
		u.step(-1)
	case fyne.KeyHome:
		u.jump(0)
	case fyne.KeyEnd:
		u.jump(len(u.entries) - 1)
	case fyne.KeyTab:
		u.toggleSidebar()
	case fyne.KeyReturn, fyne.KeyEnter:
		u.copyMarked()
	case fyne.KeyF1:
		if !u.helpClosed {
			u.setHelp(true)
		}
	case fyne.KeyEscape:
		if u.helpClosed {
			break // this press closed the help; that is all Escape does then
		}
		if u.fullscreen {
			u.setFullscreen(false)
		} else {
			u.quit()
		}
	}
}

func (u *viewer) typedRune(r rune) {
	if u.confirm != nil {
		return
	}
	u.cancelDelete()
	v := &u.vp.view
	switch unicode.ToLower(r) {
	case 'n':
		u.step(1)
	case 'p':
		u.step(-1)
	case 'f':
		u.setFullscreen(!u.fullscreen)
	case 'z':
		v.SetOne()
		u.explicitOne()
		u.vp.changed()
	case 'x':
		v.SetEnlargeFit()
		u.vp.changed()
	case '+', '=':
		v.ZoomBy(KeyStep, v.VW/2, v.VH/2)
		u.vp.changed()
	case '-':
		v.ZoomBy(1/KeyStep, v.VW/2, v.VH/2)
		u.vp.changed()
	case '[', ']':
		dq := 1
		if r == '[' {
			dq = -1
		}
		v.Rotate(dq)
		u.rememberRot()
		u.vp.changed()
	case 'b':
		u.toggleSidebar()
	case 'r':
		u.rescan()
	case 'm':
		u.toggleMark()
	case 'l':
		v.Locked = !v.Locked
		u.updateStatus()
	case 'o':
		u.openExternal()
	case '?':
		if !u.helpClosed {
			u.setHelp(true)
		}
	case 'q':
		u.quit()
	}
}

// rememberRot records the current rotation for the current photo, so it
// comes back when the photo is shown again this session.
func (u *viewer) rememberRot() {
	if len(u.entries) > 0 {
		u.rots[u.entries[u.idx].Path] = u.vp.view.Rot
	}
}

func (u *viewer) typedShortcut(s fyne.Shortcut) {
	if u.confirm != nil {
		return
	}
	u.delDown = false // a Delete with a modifier is not a plain Delete press
	u.cancelDelete()
	if c, ok := s.(*fyne.ShortcutCut); ok {
		// Shift+Delete; Ctrl+X is a Cut too, but not Secondary, and does
		// nothing.
		if c.Secondary {
			u.confirmDelete()
		}
		return
	}
	switch s.ShortcutName() {
	case (&fyne.ShortcutCopy{}).ShortcutName(), shortcutCtrlC.ShortcutName():
		u.copyImage(clipboard.PasteLimit)
	case shortcutCopyFull.ShortcutName():
		u.copyImage(0)
	case shortcutCopyPath.ShortcutName():
		u.copyPath()
	}
}

// ---- clipboard ----

// copyJob is one clipboard hand-off; run returns the message flashed when
// it succeeds.
type copyJob struct {
	run func() (string, error)
}

// copyImage copies the image as displayed, scaled down if its PNG would
// exceed limit bytes (0: never).
func (u *viewer) copyImage(limit int) {
	img, rot := u.vp.img, u.vp.view.Rot
	if img == nil {
		u.flashMsg("nothing to copy")
		return
	}
	u.requestCopy(&copyJob{run: func() (string, error) {
		m := RotateNRGBA(img, rot)
		size, err := clipboard.CopyImage(m, limit)
		if size != m.Bounds().Size() {
			return fmt.Sprintf("copied, scaled to %d×%d to stay under 15 MB (Ctrl+Alt+C: full size)", size.X, size.Y), err
		}
		return "copied", err
	}})
}

func (u *viewer) copyPath() {
	if len(u.entries) == 0 {
		return
	}
	p := u.entries[u.idx].Path
	u.requestCopy(&copyJob{run: func() (string, error) { return "copied path", clipboard.CopyText(p) }})
}

// requestCopy queues j on the single copy goroutine. A request still
// waiting when a newer one arrives is dropped: the last press wins, and only
// its outcome is flashed.
func (u *viewer) requestCopy(j *copyJob) {
	u.copies.Add(1)
	u.copyMu.Lock()
	if u.copyPending != nil {
		u.copies.Done() // superseded before it started
	}
	u.copyPending = j
	if u.copyBusy {
		u.copyMu.Unlock()
		return
	}
	u.copyBusy = true
	u.copyMu.Unlock()
	go u.copyLoop()
}

func (u *viewer) copyLoop() {
	for {
		u.copyMu.Lock()
		j := u.copyPending
		u.copyPending = nil
		if j == nil {
			u.copyBusy = false
			u.copyMu.Unlock()
			return
		}
		u.copyMu.Unlock()

		ok, err := j.run()
		u.copyMu.Lock()
		superseded := u.copyPending != nil
		u.copyMu.Unlock()
		u.copies.Done()
		if superseded {
			continue // a newer copy replaces this one on the clipboard
		}
		fyne.Do(func() {
			if u.quitting {
				return
			}
			if err != nil {
				u.flashMsg("copy failed: " + err.Error())
			} else {
				u.flashMsg(ok)
			}
		})
	}
}

// darkTheme forces the dark variant of the default theme.
type darkTheme struct{ fyne.Theme }

func (t darkTheme) Color(n fyne.ThemeColorName, _ fyne.ThemeVariant) color.Color {
	return t.Theme.Color(n, theme.VariantDark)
}
