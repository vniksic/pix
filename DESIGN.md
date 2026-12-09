# pix — a minimal image viewer

Single static-ish Go binary, Fyne GUI (OpenGL via GLFW), targets Linux. Primary
target desktop: Omarchy (Arch + Hyprland, Wayland). Must also work on X11.
No config file. Behaviour comes only from flags and keys.

Module name: `pix`. Binary: `pix`. Go 1.26 (go.mod already set up, deps fetched).

## Layout

    main.go                 flags, wiring, exit codes
    internal/scan/          directory listing (flat or recursive), image sniffing, natural sort, labels, age filter, dir watch
    internal/imgload/       decoding (all formats), animations, EXIF orientation and date taken, async LRU cache
    internal/camraw/        camera raw containers: the embedded JPEG previews, orientation, date taken
    internal/fileops/       copying marked files out, freedesktop trash, permanent delete, opening in another program
    internal/clipboard/     image/text copy via wl-copy (Wayland) or xclip (X11)
    internal/hypr/          Hyprland control-socket client (fullscreen on the current monitor)
    internal/ui/            Fyne app: window, viewport widget, sidebar, status bar, keys

Each internal package must have unit tests (`go test ./...` passes, no display
needed). UI math (fit scale, zoom-around-cursor, pan clamping, rotation
transform) lives in pure functions in internal/ui so it is testable without GL.

## Package contracts (exact signatures; other packages depend on these)

### internal/scan

```go
package scan

type Entry struct {
    Path    string      // absolute path
    Name    string      // base name
    Label   string      // display path (see Resolve)
    ModTime time.Time
    Size    int64
    Taken   time.Time   // date taken; filled when Sort == SortDate (zero otherwise or unknown)
}

type Sort int
const (
    SortName  Sort = iota // natural sort on Name, case-insensitive ("img2" < "img10")
    SortMTime             // oldest first; ties broken by natural name
    SortDate              // by date taken (Options.Taken), files without one fall back
                          // to ModTime; ties by path. Flat across the tree like SortMTime.
    SortShuffle           // by a hash of Path seeded at random per process: a new order
                          // every run, stable across rescans. Flat across the tree, and
                          // an ad-hoc list is shuffled as a whole (one group, -shuffle)
)

type Options struct {
    Sort      Sort
    Recursive bool // expand directories with ListTree instead of List (-all)
    Taken     func(path string) (time.Time, bool) // for SortDate; nil -> SortDate behaves like SortMTime
    Since     time.Time // -since: only files created at or after it (StatSince); zero = all
}

// Resolve turns CLI args into a playlist.
//   no args            -> cwd listing, start=0, roots=[cwd]
//   one dir            -> that dir's listing, start=0, roots=[dir]
//   one file           -> its parent dir's listing, start=index of that file,
//                         roots=[parent] (the file is included even if
//                         IsImage says no)
//   several args       -> ad-hoc list of exactly those paths that exist
//                         (dirs expanded, non-images dropped), roots=nil
// Directories are listed with List, or ListTree when opts.Recursive.
// Labels: in the single-root cases, the path relative to the root
// ("sub/dir/photo.jpg", or "photo.jpg" at the top). In ad-hoc lists, the
// path relative to the cwd when the file is under it, else the absolute
// path with $HOME shortened to "~". Ad-hoc lists keep argument order (each
// expanded dir sorted internally) and drop duplicates.
// With opts.Since, every file (named ones included, the single file arg
// too: it is then not pinned and the listing starts at 0) created before
// it is left out; directories are expanded whatever their own age.
// args == []string{"-"} reads newline-separated paths from os.Stdin (CRLF
// tolerated, blank lines skipped, relative paths against the cwd,
// directories expanded like other ad-hoc args, missing paths skipped),
// labelled as an ad-hoc list.
// Resolve remembers opts.Taken so later List/ListTree rescans keep the
// SortDate order.
// Returns an error only when nothing is viewable.
// Resolve is Prepare followed by Scan to the end.
func Resolve(args []string, opts Options) (entries []Entry, start int, roots []string, err error)

// ResolveReader is what "-" uses (paths read from r); for tests.
func ResolveReader(r io.Reader, opts Options) (entries []Entry, start int, roots []string, err error)

// Target is a command line resolved without listing anything.
type Target struct {
    Root      string   // listing root of the single-root cases; "" for an ad-hoc list
    File      string   // the file named on its own (Root is its parent); "" otherwise
    Paths     []string // ad-hoc list: the paths, absolute, in argument order
    Sort      Sort
    Recursive bool
    Since     time.Time // Options.Since; every scan and rescan of the Target uses it
}

// Prepare is the cheap front half of Resolve, run before the window
// opens: it stats a single argument, checks that a single directory (or
// the cwd) can be opened (no entries read), and reads stdin for "-".
// Its errors: a missing path, an unreadable directory, an unreadable
// stdin. Missing paths in an ad-hoc list are no error (skipped by Scan).
// Remembers opts.Taken like Resolve.
func Prepare(args []string, opts Options) (Target, error)
func PrepareReader(r io.Reader, opts Options) (Target, error)

// Scan lists t like Resolve, delivering the growing playlist to emit.
// Each call gets a fresh slice (never touched again) holding exactly the
// entries fully processed so far (stat + sniff + Taken for SortDate), in
// their final order, labelled as Resolve labels them; nothing is emitted
// before it is sniffed, so an entry never appears and then vanishes.
// With t.Since a file created before it goes after its one stat
// (StatSince), never opened. The
// first snapshot goes out as soon as 8 entries are in, later ones at most
// every 100ms, and the last one has done=true (exactly once). Calls are
// sequential, on the caller's goroutine. Cancelling ctx stops new file
// work and returns at once; emit is not called again. t.File is in every
// snapshot (unless t.Since leaves it out); an unreadable root gives an
// empty listing (but for t.File).
func Scan(ctx context.Context, t Target, emit func(entries []Entry, done bool))

// ScanList and ScanTree are List and ListTree delivering snapshots like
// Scan, limited by since as Target.Since (zero: no limit). An unreadable
// dir/root is returned as the error, with no emit. List and ListTree are
// these run to the end with no limit.
func ScanList(ctx context.Context, dir string, sort Sort, since time.Time, emit func(entries []Entry, done bool)) error
func ScanTree(ctx context.Context, root string, sort Sort, since time.Time, emit func(entries []Entry, done bool)) error

// StatSince is os.Stat (follows symlinks) when since is zero. Otherwise a
// file created before since is an error (a directory never is), and the
// one stat call also gives the creation time: on Linux statx(2) with
// STATX_BTIME, the birth time when the mask has it (and it is non-zero),
// else the mtime, per file (sshfs reports none; kernels without statx get
// os.Stat). Other OSes: always the mtime. Never the EXIF date. Every way a
// file enters a playlist goes through it: the workers' stat, statAll, the
// pinned file (scanRoot and ui's withPinned) and ui's re-stat of an
// ad-hoc list. The lookup is the variable statBorn, faked in tests (birth
// times cannot be set).
func StatSince(path string, since time.Time) (os.FileInfo, error)

// How the streaming scans work: directory reads are sequential on one
// goroutine (the tree walk feeds files as it goes); the per-file work
// (stat, sniff, Taken) runs on a pool of 16 workers (const workers). A
// listing is one group sorted with Compare; an ad-hoc list has one group
// per argument (an expanded directory sorted within its group, labelled
// with its own listing's labels for sorting and relabelled for the
// snapshot), groups in argument order, duplicates dropped at discovery,
// so worker timing never changes the order. The ad-hoc arguments are
// stat'ed concurrently ahead of the in-order discovery (statAll).

// List returns the readable images directly inside dir (no recursion),
// hidden files (leading dot) excluded, sorted. Symlinks followed.
// Label = Name.
func List(dir string, sort Sort) ([]Entry, error)

// ListTree returns the readable images in root and all its subdirectories,
// Label relative to root. Hidden files and dirs skipped; symlinked files
// followed, symlinked dirs not (no cycles); unreadable subdirs skipped.
// SortName: each directory's own images first (natural order), then its
// subdirectories in natural order, each recursively, so a directory's
// pictures stay together. SortMTime: one flat oldest-first order over the
// whole tree, ties by path.
func ListTree(root string, sort Sort) ([]Entry, error)

// Compare is the order List and ListTree sort by (mtime for SortMTime,
// then tree order on Label, then Path). RelLabel is the Label of path in a
// listing rooted at root (path itself when not under root).
func Compare(a, b Entry, sort Sort) int
func RelLabel(root, path string) string

// IsImage sniffs the first 64 bytes. Must recognise:
// JPEG, PNG, GIF, WebP (RIFF....WEBP), BMP, TIFF (II*\0 / MM\0*, which
// also covers CR2, NEF, ARW, DNG, PEF), HEIC/HEIF (ftyp
// heic|heix|hevc|mif1|msf1), AVIF (ftyp avif|avis), JPEG XL (FF 0A, or
// 00 00 00 0C 4A 58 4C 20 0D 0A 87 0A), and the raw files with their own
// signature: ORF (IIRO, IIRS, MMOR), RW2 (IIU\0), RAF
// ("FUJIFILMCCD-RAW "), CR3 (ftyp crx).
// Never uses the file extension.
func IsImage(path string) bool

func NaturalLess(a, b string) bool

// Watch calls onChange (debounced ~300ms, from a goroutine) whenever files
// appear/disappear/change in dir. stop() releases the watcher.
func Watch(dir string, onChange func()) (stop func(), err error)

// WatchTree is Watch over root and every non-hidden, non-symlinked
// subdirectory (the tree ListTree lists). Directories created later are
// added as they appear. At most 2000 directories are watched; past that,
// deeper changes need `r`.
func WatchTree(root string, onChange func()) (stop func(), err error)
```

### internal/imgload

```go
package imgload

// Decode opens and decodes path with every supported format registered
// (image/jpeg, image/png, image/gif, x/image/webp, x/image/tiff,
// x/image/bmp, gen2brain/heic, gen2brain/avif, gen2brain/jpegxl), then
// applies EXIF orientation (rwcarlsen/goexif) for JPEG/TIFF/WebP where present.
// Result is always *image.NRGBA (convert if needed) so the renderer has
// one fast path. An animated GIF, WebP or PNG (APNG) decodes to its
// first frame here; the loader's Meta.Anim carries the animation (see
// "Animations" below).
// A camera raw file (camraw.Parse says so; checked first, by content, so
// a raw file with a TIFF header never reaches x/image/tiff) is read only
// where its structure and preview are, not whole: the image is the
// largest of its embedded JPEGs that image/jpeg decodes (sensor data
// stored as lossless JPEG fails and is passed over), held to the same
// size limit as any image, turned by camraw's Orient exactly once (the
// JPEG's own Exif orientation is never applied). No such JPEG: IFD0 by
// x/image/tiff when it is an uncompressed RGB thumbnail (DNG), else the
// error "no embedded preview in this CR2 file". Sensor data is never
// demosaiced.
func Decode(path string) (*image.NRGBA, error)

// Loader is an async LRU cache in front of Decode.
type Loader struct{ /* unexported */ }

// NewLoader keeps at most capacity decoded images (recommend 6) and runs
// decodes on up to workers goroutines (recommend 2).
func NewLoader(capacity, workers int) *Loader

// Get blocks until path is decoded. Errors are cached too (so a broken
// file does not re-decode on every visit) but evicted like images.
func (l *Loader) Get(path string) (*image.NRGBA, error)

// GetMeta is Get that also returns the file's Meta, cached with the image.
func (l *Loader) GetMeta(path string) (*image.NRGBA, Meta, error)

// Meta is what pix reads from a file besides its pixels.
type Meta struct {
    Taken time.Time // EXIF DateTimeOriginal (fallback: DateTime); zero when absent
    Raw   string    // camera raw format (camraw.Info.Format) when the image is a
                    // raw file's embedded preview; "" otherwise
    Anim  *Anim     // the animation, when the file is an animated GIF, WebP or
                    // APNG; filled by the loader's decode only (never ReadMeta)
}

// ReadMeta parses only the EXIF block (JPEG APP1, TIFF, WebP EXIF chunk,
// HEIC/AVIF where trivially available; for a raw file, what camraw.Parse
// reads); never decodes pixels. Errors give a zero Meta.
func ReadMeta(path string) Meta

// Taken is ReadMeta(path).Taken and whether it is set (scan.Options.Taken).
func Taken(path string) (time.Time, bool)

// Prefetch schedules decodes without blocking; already-cached paths are noop.
func (l *Loader) Prefetch(paths ...string)

// Invalidate drops path from the cache (used after dir rescans when mtime changed).
func (l *Loader) Invalidate(path string)

// SetByteBudget caps cached pixel bytes (sum of len(img.Pix), an
// animation's frames included; default
// DefaultByteBudget = 1.5 GiB) on top of the count cap. LRU entries beyond
// either cap are evicted; the image last asked for by Get is always kept.
func (l *Loader) SetByteBudget(n int64)
```

#### Animations

```go
// Anim is a decoded animation; never modified, so players may share it.
type Anim struct {
    W, H   int     // canvas size, before Orient
    Frames []Frame
    Loops  int     // times the whole animation plays; 0 = forever
    Orient int     // EXIF orientation applied to every canvas (WebP)
}
type Frame struct {
    Img     *image.NRGBA  // the frame's own pixels; Img.Rect is its place on the canvas
    Delay   time.Duration // <= 10ms counts as 100ms, as in browsers
    Blend   bool          // alpha-composite over the canvas; false: replace its area
    Dispose Dispose       // DisposeNone, DisposeBackground (clear to transparent),
                          // DisposePrevious (back to the canvas before the frame)
}
func (a *Anim) Play() *Player
// Next returns a new canvas (never modified afterwards) with the next frame,
// oriented, and its delay; after the last frame it starts over from a clear
// canvas, and ok is false once the animation has played Loops times.
func (p *Player) Next() (img *image.NRGBA, delay time.Duration, ok bool)
```

decodeAnim (in decodeFile, before the still decoders) recognises the
three formats by content: GIF by image/gif.DecodeAll (LoopCount 0 =
forever, -1 = once, n = n+1 plays); WebP by its VP8X animation flag, the
ANIM loop count and the ANMF frames, each decoded by x/image/webp from a
standalone WebP made of its chunks (VP8L, VP8, or VP8X+ALPH+VP8); APNG by
its acTL chunk, each fcTL frame decoded by image/png from a standalone PNG
(IHDR with the frame's size, PLTE, tRNS, its IDAT or fdAT data; an IDAT
before the first fcTL is a default image, not a frame). The canvas starts
transparent and background disposal clears to transparent (the WebP
background colour and the GIF background index are ignored, as browsers
do). Frames keep only their own area, so a screen recording that changes a
few lines costs little memory; the player composes each canvas from the
one before (a copy, then the frame), in about a millisecond for 1400×900.
The frames are sized from the container before anything is decoded (for
GIF a walk of its blocks, gifFrameCost): beyond maxAnimBytes (512 MiB of
frame pixels) the file is decoded still, as before. A still GIF or PNG, or
an animation of one frame, is no animation. If the animation fails to
decode the still decoder is tried; if that fails too, the animation's
error (which names the frame) is reported. Animated AVIF, JPEG XL and HEIC
are not played: their decoders' DecodeAll decodes every frame, full size,
with no way to bound it first.

### internal/camraw

```go
package camraw

type Info struct {
    Format string   // "CR2", "CR3", "NEF", "ARW", "DNG", "PEF", "ORF", "RW2", "RAF",
                    // or "raw" (another TIFF-based raw file)
    Orient int      // EXIF orientation (1..8, 1 if absent) the previews are shown with:
                    // IFD0's (CR3: CMT1's; RAF: its JPEG's Exif). Never a preview's own.
    Taken  string   // DateTimeOriginal (Exif IFD; CR3 CMT2), else IFD0 DateTime, as stored
    JPEGs  []Region // embedded JPEGs found (inside the file, starting FF D8 FF), file order
    Thumb  bool     // IFD0 is an uncompressed RGB image (a DNG thumbnail)
}
type Region struct{ Off, Len int64 }

// Parse reports whether r (size bytes) is a camera raw file and describes it.
func Parse(r io.ReaderAt, size int64) (Info, bool)
```

Told apart by content only: RAF and CR3 by signature; ORF and RW2 by
their TIFF-like magic; with a plain TIFF header, CR2 by "CR\x02" at byte
8, DNG by a DNGVersion tag in IFD0, NEF/ARW/PEF/"raw" by an IFD with a CFA
or LinearRaw photometric interpretation (named by IFD0's Make). A TIFF
with none of these is not raw, and decodes as a TIFF as before.
Where the previews are looked for:

- TIFF-based: the IFD0 chain and SubIFDs (two levels), in each IFD that
  is not sensor data a JPEGInterchangeFormat/Length pair and a single
  strip (CR2 IFD0, DNG previews, NEF/ARW/PEF JpgFromRaw); RW2 also IFD0
  tag 0x2e; ORF the CameraSettings IFD (0x2020) of an "OLYMPUS\0" or
  "OM SYSTEM" maker note, offsets from the note's start (the old "OLYMP\0"
  notes are not read).
- CR3: moov's Canon uuid box (CMT1 = IFD0, CMT2 = Exif IFD), the first
  sample of each trak (stsz + co64/stco; track 1 is a full-size JPEG),
  and the PRVW box (1620×1080) in the preview uuid box.
- RAF: offset and length at bytes 84 and 88 (big-endian); its Exif APP1
  supplies Orient and Taken.

Offsets and lengths are untrusted: every read is bounds-checked against
the file (or the enclosing box), at most 64 IFDs of at most 1000 entries
are visited (each once), a value read is at most 64 KiB, and a CR3 box
lists at most 256 children. A damaged file gives fewer previews, never a
panic (fuzzed: FuzzParse).

### internal/fileops

```go
package fileops

type CopyResult struct {
    Src, Dst string
    Skipped  bool   // an identical file was already there (Dst names it)
    Rotated  bool   // the rotation asked for is stored in Dst's EXIF orientation
    RotLost  string // why a rotation asked for was not stored ("png",
                    // "jpeg: no room in EXIF", ...); Dst is then a plain copy
    Err      error
}

// CopyAll copies each src into dir (created 0755 if missing), never
// overwriting: the destination is the base name; if that exists and is
// byte-identical (size, then content) to what the copy would hold, the
// copy is Skipped, else name-2.ext, name-3.ext ... is tried until free.
// Two srcs with the same base name in one call get distinct names. Copies
// keep the mtime; a partial copy is removed on error (written to a temp
// file in dir, synced, then linked or renamed into place). Results are in
// the order of srcs. Sources are only ever read.
//
// rot (nil: none) gives each src's view rotation in clockwise quarter
// turns. A JPEG copied with a rotation gets the EXIF orientation
// RotateOrientation(existing or 1, rot), losslessly: the copy is a
// rewritten header followed by the source's bytes verbatim from a cut
// point before the image data.
//   - IFD0 has Orientation (SHORT, count 1): its value is patched in
//     place (same length).
//   - no Exif APP1: a minimal one ("Exif\0\0", big-endian TIFF, IFD0 with
//     only Orientation) is inserted after SOI, after any leading APP0s
//     (JFIF, JFXX).
//   - Exif without Orientation: nothing inside the TIFF block moves (its
//     offsets would break); a new IFD0 (old entries verbatim plus
//     Orientation, sorted by tag, same next-IFD pointer) is appended at the
//     end of the block, word aligned, and the header's first-IFD offset
//     points at it. If the APP1 would exceed 65535 bytes: plain copy, RotLost.
// Anything unexpected in the header (markers, lengths, byte order, IFD
// bounds; looked for in the first MiB) and every other format: plain
// copy with RotLost. Whole turns (rot % 4 == 0) are a plain copy.
// RotLost names a camera raw file by camraw's Format in lower case
// ("cr2", "nef", "raf", ...), not "tiff"; pix never writes into a raw
// file or its copy.
func CopyAll(srcs []string, dir string, rot func(src string) int) []CopyResult

// RotateOrientation returns the EXIF orientation (1..8) that displays like
// orientation o followed by q clockwise quarter turns (o outside 1..8
// counts as 1): one turn maps 1→6→3→8→1 and 2→7→4→5→2.
func RotateOrientation(o, q int) int

// Trash moves path to the freedesktop trash: the home trash
// ($XDG_DATA_HOME/Trash or ~/.local/share/Trash, files/ + info/*.trashinfo)
// or, on another filesystem, $topdir/.Trash/$uid or $topdir/.Trash-$uid.
// The file is never removed unless the move succeeded. Pure Go, no gio.
func Trash(path string) error

// Delete removes path for good (os.Remove, no trash): the only place pix
// deletes a file outright. Lstat first; anything but a regular file or a
// symlink (removed as the link only, never its target, as Trash and rm
// do) is refused and left alone. A missing path is an error.
func Delete(path string) error

// OpenExternal starts $PIX_OPEN (a program name, argument = path) or
// xdg-open with the path, detached (Setsid), stdio on /dev/null.
func OpenExternal(path string) error
```

### internal/clipboard

```go
package clipboard

// CopyImage PNG-encodes img and hands it to the system clipboard.
// Backend selection: if $WAYLAND_DISPLAY is set and wl-copy is in PATH ->
//   `wl-copy --type image/png` (stdin). Else if xclip in PATH ->
//   `xclip -selection clipboard -t image/png -i`. Else ErrNoBackend.
// With limit > 0 a PNG over limit bytes is redone from img scaled down
// until it fits; returns the copied size. Ctrl+C passes PasteLimit (15 MB:
// WhatsApp Web refuses 16 MB+ pastes), Ctrl+Alt+C passes 0.
// Both tools fork and keep serving the selection after we return, which is
// what X11/Wayland require. Do not wait on the child beyond stdin close +
// a short timeout; wl-copy may legitimately stay alive.
func CopyImage(img image.Image, limit int) (image.Point, error)

// CopyText puts s on the clipboard with the same backend selection
// (wl-copy / xclip -selection clipboard).
func CopyText(s string) error

var ErrNoBackend = errors.New("clipboard: neither wl-copy nor xclip found")
```

### internal/ui

```go
package ui

type Options struct {
    Target     scan.Target    // what to show (scan.Prepare); scanned by the viewer.
                              // Target.Root is watched (WatchTree when Recursive);
                              // ad-hoc lists are not
    Fullscreen bool           // start fullscreen
    Sidebar    bool           // sidebar visible at start
    Loader     *imgload.Loader
    OutDir     string         // -out: copy destination for marked files ("" = none)
    Stdout     io.Writer      // receives the marked paths at exit (default os.Stdout)
}

// Run builds the Fyne app and blocks until the window closes, then copies
// marked files not yet copied to OutDir and prints the marked paths to
// Stdout (see "Marks"). A failed exit copy is returned as the error.
func Run(opts Options) error
```

## UI behaviour

### Startup and scanning

main only runs scan.Prepare before the window opens, so the window is up
at once however big or slow the directory. The file named on the command
line (Target.File) is stat'ed and shown immediately; everything else
arrives from a background scan.Scan whose snapshots go through the same
path as rescans: startScan (cancels the scan in progress, numbers the
new one in scanSeq, main goroutine only) and applyEntries on the main
goroutine via fyne.Do. Scan goroutines never touch viewer state.

- applyEntries drops snapshots of any scan older than the latest started;
  every snapshot of the latest one applies. The current image is kept by
  path, so its index and the count move as entries sort in before it.
- Until a scan's last snapshot, the entries of the current playlist that
  it has not reached yet keep their place (mergeListing), so a rescan on a
  slow mount never empties the list; files that are gone leave with the
  last snapshot. Files trashed or deleted while a scan runs are filtered
  out of its snapshots.
- The pinned file is added to every listing snapshot by withPinned on the
  scan goroutine (it may stat the file).
- While the scan of the startup (or a rescan that has delivered a partial
  snapshot) runs, the status line has a `scanning…` part, and an empty
  playlist shows "scanning…" in the viewport; "no images" only once the
  scan is done (with -since: "no images created since 2006-01-02 15:04",
  the cutoff, since older ones may well exist). A scan that finds nothing leaves the window open on "no
  images" (exit code 0 on quit).
- With --since the status line has a `since AGE` part (AGE as typed,
  ui.Options.Since) after the position, and after "no images" or a lone
  "scanning…".
- The sidebar is built before the list is known: an ad-hoc list
  switches to two-line rows (a new list widget) once a label with a
  directory part arrives.
- The sidebar is reselected (and scrolled) only when the current entry's
  index changes, so it can be scrolled while a scan fills it.
- Quitting cancels the scan and does not wait for it; the marked-path
  output and the exit copy use the playlist as it is at close.
- After any window resize the viewport is painted twice more, 40 and
  120ms later (viewport.onResized, viewer.repaintAfterResize). Hyprland
  tiles a new window right after mapping it and never shows the frame
  painted right after that resize, only a later one; without the spare
  frames the pre-resize frame stays on screen, stretched to the tile,
  until something else repaints.

Window: HBox( sidebar | VBox( Stack( viewport, help ), status ) ). Sidebar fixed width ~280pt,
hidden in fullscreen and when toggled off. Window title = the entry's Label.
Background: near-black (#111) behind the image.

### Viewport (custom Fyne widget wrapping canvas.Raster)

The raster generator receives the viewport size in *device pixels* and returns
an *image.NRGBA of that size. Draw with golang.org/x/image/draw.Transform
using one affine matrix that composes: rotation about the image centre,
scale, translation (pan). Only the visible region is computed, so huge images
cost no more than the screen does. Rotation is view-only; never re-encode.

Two interpolators: draw.ApproxBiLinear while the user is dragging/zooming
(and whenever the scale is exactly 1.0, where it is a plain copy), and
draw.CatmullRom for a "settle" re-render 120ms after interaction stops.
Cache the last settled frame; do not re-render if nothing changed.

Below 0.5 both interpolators read from a mip level instead of the original:
the image box-downsampled by 2, repeatedly (smallest level whose scale is
still >= the view scale, so the remaining downscale is 1×–2×). Levels are
built lazily off the main goroutine (parallel over rows), cached with the
image and dropped when it changes; until a level exists the best existing
one is used. 1:1, zoom-in and the enlarging fit always read the original
(no level is built above 0.5), at a cost per viewport pixel that does not
depend on the scale: a 16×16 icon enlarged on a 4K screen allocates
nothing beyond the frame itself.

Modes:
- Fit: scale = min(vw/rw, vh/rh) where rw,rh are the *rotated* image dims;
  image centred. Two kinds, one mode (ModeFit) and a flag (View.Enlarge):
  - plain fit: never above 1.0, so a small image is shown 1:1. pix starts
    in it; `f` from 1:1 or free zoom, and an image change after free
    zoom, return to it.
  - enlarging fit (`x`, and double-click's Fit side): also scales a small
    image *up* to fill the viewport (window, or screen in fullscreen),
    capped at MaxScale (64). Sticky like Fit: kept across image changes,
    resizes, rotation and (un)fullscreening (`f` keeps it, never starts
    it), and with the lock; 1:1 (`z`, double-click, a zoom snapping to 1)
    and wheel / +/- zoom end it. Zooming starts from the enlarged scale,
    so zooming out goes on smoothly from there; the zoom floor stays a
    tenth of min(fit, 1). The status line shows the true percentage
    (above 100%).
- 1:1: scale 1.0, centred on first entry (or on the cursor point if coming
  from a wheel zoom).
- Free zoom: any scale from wheel / +/-; zoom around cursor position
  (the image point under the cursor stays under the cursor).

Pan: left-drag moves the image by the drag delta (device px). Shift held at
MouseDown => delta × 4. Pan is clamped so the image never leaves the
viewport entirely: if the image is smaller than the viewport on an axis it
is centred on that axis; otherwise edges stay within the viewport.
Cursor turns to a grab hand while dragging if Fyne supports it (desktop.Cursorable).

Changing image: keep the current mode (fit stays fit, enlarging or not;
1:1 stays 1:1 recentred; free zoom resets to the plain fit). Rotation resets to 0 on image change, unless
the photo has a remembered rotation (below).

View lock (`l`, View.Locked): while locked, changing image keeps the mode,
scale, rotation and pan offsets instead (offsets clamped for the new image
size; Fit re-fits with the kept rotation, enlarging if it was), so a series of shots can be
compared at the same spot. "loading"/error messages keep the rotation too.

Animation (viewer.startAnim): once an image with Meta.Anim is installed,
a goroutine of its own composes each next frame (Player.Next) while the
one before is on screen, waits out the delay, and puts it up via fyne.Do
with viewport.SetFrame, which swaps the pixels (new mip chain) and keeps
the view as it is (mode, scale, pan, rotation, lock); the next delay
counts from then, so a slow main goroutine slows the animation rather than
queueing frames. stopAnim (show, showNone, quitting) closes the playback's
channel; a frame already queued checks that its playback is still the
current one before it is shown. An animation with a loop count stops on
its last frame. Ctrl+C copies the frame on screen.

Remembered rotation: `[` / `]` (and `m`, marking: "this one, as shown")
store the resulting rotation (0..3, 0
included) for the current photo in a map on the viewer, keyed by absolute
path, in memory only (never written to the photo; copies to `-out`
store it, see "Marks"). When an image is installed
(the load loop's fyne.Do, after View.SetImage's lock logic) its rotation is
the pure rotationFor: the remembered value for its path, else the rotation
the lock carried over (when locked), else 0; it is applied with
View.SetRot, which goes through Rotate (Fit re-fits). The lock still keeps
mode, scale and pan. The map survives rescans and `--all` lists; a trashed
or deleted file's entry is dropped, a renamed file simply starts afresh. Ctrl+C copies
the displayed rotation, so it includes the remembered one.

### Keys (global, via Canvas().SetOnTypedKey / SetOnTypedRune / AddShortcut)

    PageDown, Space, Right, n     next image
    PageUp, Backspace, Left, p    previous image
    Down / Up                     next / previous image (like Right / Left)
    Home / End                    first / last
    f                             toggle fullscreen; entering fullscreen -> Fit (plain, or enlarging if that was on)
    z                             1:1; in fullscreen also hides the status bar (shown again by Fit via x/double-click, or leaving fullscreen)
    x                             enlarging Fit (small images scaled up to the window / screen); sticky until z or zoom
    + / = / -                     zoom in / out (×1.25 steps), around viewport centre
    [ / ]                         rotate 90° CCW / CW (view only), stays in current mode (re-fit if Fit); remembered per photo for the session
    Ctrl+C                        copy image to clipboard (PNG, *as displayed rotation applied*, scaled down if over 15 MB)
    Ctrl+Alt+C                    as Ctrl+C but never scaled down
    Ctrl+Shift+C                  copy absolute path as text
    Tab, b                        toggle sidebar (both; Fyne may eat Tab for focus)
    r                             rescan directory now
    m                             mark / unmark the current image
    Enter                         copy marked files not yet copied to -out (in a goroutine)
    Delete                        first press asks; a second press within 1.5s moves the file to the trash
    Shift+Delete                  delete the file permanently, after a confirmation dialog (Enter deletes, Escape cancels)
    l                             lock / unlock the view across image changes
    o                             open the file in another program ($PIX_OPEN or xdg-open)
    ?, F1                         show the help (the key list); any key closes it
    Escape                        leave fullscreen if in it, else quit
    q                             quit

Mouse: wheel = zoom around cursor (×1.1 per notch; GLFW reports 1.5 per
notch on Wayland vs 1 on X11, so deltas are divided by 1.5 on Wayland); left-drag = pan;
Shift+left-drag = fast pan; double-click = toggle Fit/1:1 (from Fit of
either kind to 1:1 at the cursor; otherwise to the enlarging Fit, as `x`).

### Help

`?` (a rune, so whatever layout produces it) or F1 shows the key list as
an overlay over the viewport only: a dark translucent rectangle with the
text centred on it in the monospace font, light on dark. The sidebar and
the status bar stay as they are, and the image underneath is left alone
(no reload, no view change); hiding the overlay reveals it unchanged. Too
short a viewport shows the list from the top, cut off (lines that do not
fit are not drawn); there is no scrolling. The overlay is not focusable
(the viewport keeps the keyboard) and its MinSize is zero (it never grows
the window's minimum size).

Any key press closes it (modifiers alone excepted) and is then handled as
usual, so `?` then PageDown pages and `f` toggles fullscreen. `?`, F1 and
Escape only close it: Escape then neither leaves fullscreen nor quits. The
decision is made in keyDown (helpPress), which every physical press reaches
before its typedKey, shortcut and typedRune; it records that the press
closed the help (helpClosed) for the ?, F1 and Escape handlers, including
that key's auto-repeat. A mouse button pressed on the overlay closes it;
the wheel over it does nothing.

The text is the pure function helpText(): the keys in two aligned
columns (keys wrapped at 18 characters, actions at 40, no line over 60),
grouped with blank lines (navigation; view; marks and files; copying; the
list; help and quit). README.md's key table
is the source of truth; a test checks that both name the same keys.

### Fullscreen

pix's own `fullscreen` flag drives everything (sidebar hiding, Fit,
Escape); Fyne's flag is never read. Putting the *window* in fullscreen:

- Fyne's `SetFullScreen` uses GLFW's monitor for the window, which on
  Wayland does not exist (no global positions), so it always picks the
  primary monitor.
- On Wayland under Hyprland (`HYPRLAND_INSTANCE_SIGNATURE` set and its
  control socket present) pix instead asks Hyprland over
  `$XDG_RUNTIME_DIR/hypr/$SIG/.socket.sock` (`/tmp/hypr/...` on old
  versions), one request per connection: `j/clients` to find our mapped
  window by pid (and skip the request if it is already in the wanted
  state), then
  - Lua config (Hyprland 0.56+, where `dispatch X` means
    `return hl.dispatch(X)`):
    `dispatch hl.dsp.window.fullscreen_state({ internal = 2, client = 2, action = "set", window = "pid:<pid>" })`
    (`0`/`0` to leave); it targets the window directly, no focus change;
  - hyprlang config (0.42+):
    `[[BATCH]]dispatch focuswindow pid:<pid>;dispatch fullscreenstate 2 2`
    (`0 0` to leave).

  The Lua form is tried first; on a reply that is not `ok` the hyprlang
  batch follows (each syntax is rejected harmlessly by the other config
  type), and the form that worked is used alone from then on. The
  compositor keeps the window on its monitor and GLFW sees an ordinary
  configure/resize. No cgo, no hyprctl.
- The request runs off the main goroutine (1s timeout). Hyprland can only
  act on a mapped window, so `-fullscreen` sends it on the viewport's first
  frame, retrying 5 × 100ms while the window is unknown. Any other failure
  is logged once and Fyne's `SetFullScreen` is used instead (and to leave a
  fullscreen Fyne entered).
- X11 and other Wayland compositors use Fyne directly.

### Sidebar

widget.List of entries. Current item selected and scrolled into view
whenever the image changes. Clicking an item shows it. Focus must return to
the viewport so keys keep working (unfocus the list after selection).

Each item shows the Label split at its last `/`: the file name, and under
it the directory part in smaller, dimmer text (caption size, low
importance). widget.List needs one item height, so the template always has
both lines; an item without a directory part hides the second line and
centres the name. Two-line items are used in recursive single-root mode
(new subdirectories may appear) and for ad-hoc lists where some Label has
a directory part; otherwise (plain directory listing) items are one line.
Long text is truncated with an ellipsis. A marked entry's name starts with
"★ " (same row height either way).

### Status bar

One line, small text, left aligned, parts three spaces apart:

    sub/name.jpg ★   12/87   scanning…   4000×3000   2024-05-01 14:03   33%   ↻90°   lock   3 marked   <message>

The Label, "★" when the image is marked, position, "scanning…" while the
playlist is still being filled in (statusInfo.Scanning; with no images
yet it replaces "no images"), dimensions (of a raw file's preview:
"1616×1080 ARW preview", from Meta.Raw, since it may be smaller than the
sensor), date taken
(EXIF, "2006-01-02 15:04", only when present), zoom, rotation (only when
≠0), "lock" while the view is locked, "N marked" when N > 0, and a transient
message (2s). Show `error: <msg>` in place of dims if decode failed (the
viewport shows a plain message too; paging must still work past broken
files). It is composed by the pure function statusText (tested headless).

### Marks, copying out, trash, delete

- `m` toggles a mark on the current file (a set keyed by path; marks of
  files that leave the listing are kept and count again if they return).
- `Enter` copies the marked files not copied yet to `-out` with
  fileops.CopyAll, in playlist order, off the main goroutine (one copy at a
  time), then flashes `copied 3 to DIR`, `copied 2, skipped 1 (already
  there)`, or the first error. Without `-out`: `no -out directory`.
- Each copy gets the photo's session rotation (copyRots, taken on the main
  goroutine when the copy starts, and in OnClosed for the exit copy): the
  remembered one from `rots` (marking also remembers the shown rotation,
  so a photo marked under the view lock keeps the carried-over one), and
  for the image on screen (not loading, not failed) the rotation it is
  shown with. A rotated JPEG's copy stores it in
  its EXIF orientation (see fileops); other formats, raw files included,
  are copied unchanged.
  The summary adds `(2 rotated)` (copies made with it stored) and
  `, rotation not stored for 1 (png)` (reasons, sorted and deduplicated).
  A file already copied is skipped as before even if it was rotated
  afterwards: rotate before copying.
- Quitting (q, Escape, closing the window): the window's OnClosed handler
  (main goroutine, every quit path) snapshots the playlist order and sets
  `quitting`, after which callbacks leave the state alone. Once
  ShowAndRun returns, Run waits for clipboard, copy-out and trash or delete
  goroutines, then, if `-out` is set, synchronously copies the marked files
  not yet copied (one summary line on stderr; a failure exits 1), and
  finally prints every marked path, absolute, one per line, in playlist
  order, to stdout.
- Nothing else writes to stdout: main moves the real stdout to a
  close-on-exec descriptor for that list and points fd 1 at stderr, so
  Fyne, GL drivers, C decoders and child processes cannot pollute a pipe.
- `Delete` flashes `Delete again to trash <name>`; a second press on the
  same file within 1.5s runs fileops.Trash in a goroutine. On success the
  entry leaves the playlist and the marks, its decode is invalidated, the
  next image is shown (the previous if it was the last; "no images" if
  none) and `trashed <name>` flashes. On error the error is flashed and the
  entry stays. Any other key (modifiers alone excepted) cancels the pending
  Delete.
- Only physical presses count, and Shift+Delete never counts as one. The
  GLFW driver calls KeyDown for every press first (no modifier bits in the
  event); then, with Shift, it turns Delete into `fyne.ShortcutCut{Secondary:
  true}` for TypedShortcut and skips TypedKey, while a plain Delete goes to
  TypedKey; auto-repeat goes to TypedKey (or TypedShortcut) without a
  KeyDown. So keyDown(Delete) only sets `delDown`, typedKey(Delete) runs
  the two-press logic only if `delDown` is set (and clears it), and every
  shortcut clears it. A prompt followed by Shift+Delete therefore opens the
  dialog instead of trashing, and holding Delete never trashes.
- `Shift+Delete` (typedShortcut: a `*fyne.ShortcutCut` with Secondary; Ctrl+X
  is a Cut without it and does nothing) drops a pending Delete prompt and
  opens a modal confirmation over the window: title `Delete permanently?`,
  the file's Label, `will be deleted for good. It will not go to the
  trash.`, buttons Cancel and Delete (danger colour). It is not opened with
  an empty playlist, for a file being trashed or deleted, or when one is
  open. It is fyne's confirm dialog rebuilt from widget.NewModalPopUp
  (confirm.go): importing fyne's dialog package would pull in a module
  (FyshOS/fancyfs) that pix does not otherwise need. The ShortcutCut is
  also registered on the canvas, for when nothing is focused.
- While the dialog is open (`u.confirm` non-nil) the key handlers (typedKey,
  typedRune, keyDown, typedShortcut) check it first, before the help and
  the Delete prompt: Enter/Return confirms, Escape cancels, every other key,
  rune and shortcut is ignored, so nothing pages, quits or leaves
  fullscreen behind it. The auto-repeat of the Enter or Escape that closed
  it is ignored too (`confirmClosed`, cleared by the next KeyDown), so
  holding Escape does not go on to quit. The popup's overlay has its own
  focus manager with nothing focused, so keys arrive through the canvas
  fallbacks (SetOnKeyDown, SetOnTypedKey, SetOnTypedRune, the canvas
  shortcuts), which call the same handlers. focusViewport does nothing
  while it is open (the viewport keeps its focus in the content underneath,
  and onFocusOff must not fight the overlay); Tab, which Fyne uses to move
  focus onto a dialog button (where Enter and Escape would no longer reach
  the viewer), is followed by an Unfocus of the overlay. Mouse clicks on the
  buttons work as usual. Cancel, Escape (Hide) and Delete, Enter (Confirm)
  all close the popup and then run one callback (false / true), which clears
  `u.confirm` and refocuses the viewport.
- Confirming deletes the file the dialog named (even if a rescan moved the
  playlist meanwhile) with fileops.Delete in a goroutine, through the same
  path as the trash (remove/removed): `trashing` marks the path in flight
  for both, so the two cannot race on one file; on success marks and the
  copied flag go, the entry leaves the playlist as above and `deleted
  <name>` flashes; on error the error is flashed and the entry stays.
- `o` runs fileops.OpenExternal on the current file in a goroutine and
  flashes an error, if any.

### Directory watching

If Target.Root != "", scan.Watch(Root) (scan.WatchTree when Recursive) ->
rescan on the main goroutine: startScan with scan.ScanList (ScanTree when
Recursive), applied snapshot by snapshot as above; keep the current file
selected by path (if it vanished, clamp index), refresh sidebar. Also
triggered by `r` (also while the startup scan runs: it is replaced). The file
named on the command line stays in the list while it exists even if the
listing leaves it out (hidden, unsniffable); it is inserted at its sorted
position with its Label recomputed relative to Root. Ad-hoc lists are not
watched; `r` re-stats them (ignored while the startup scan still runs).
With -since every rescan, the re-stat and the pinned file use
Target.Since, the cutoff main fixed at startup: nothing drops out as the
session goes on, a file created later comes in, and one created before
the cutoff (an old file moved in keeps its birth time) does not.

### Prefetch

Paging is gated on display, so a held PageDown (or any next/previous key)
shows every image instead of skipping to wherever the key repeat got to. A
step that arrives while the current image is still loading, or less than
`minDwell` (100ms, a constant in internal/ui/paging.go) after it was
rendered, is not taken but kept as the one pending step (not a queue; the
newest direction wins). When the image renders (or its error message does)
the pending step runs after whatever is left of the dwell. A single press on
an image already shown is immediate. Home/End, sidebar clicks, quitting,
trashing or deleting the current file and rescans that remove it drop the
pending step.
The load loop still coalesces requests as a safety net. The decision is the
pure gateStep.

Look-ahead follows the last step direction d (+1 until the first step):
once image i is decoded, one Prefetch(i+d, i+2d, i+3d, i+4d, i-d) call
(prefetchOrder) queues them in that order, ahead of older prefetches, so
i+d is decoded first. main uses NewLoader(10, 4): four decodes in parallel,
and a cache holding the look-ahead plus a few images behind.

## main.go flags

    pix [flags] [path ...]
    pix [flags] -        paths read from stdin, one per line (ad-hoc list)
      -all               include subdirectories recursively (also --all); applies
                         to the cwd, to directory args, and to a single file arg
                         (its parent is listed recursively, starting at the file)
      -sort name|mtime|date  (default name; date = EXIF date taken, files
                         without one by mtime; mtime and date are flat over the tree)
      -shuffle           random order (SortShuffle), new each run; exit 2 if
                         combined with an explicit -sort
      -since AGE         only files created (StatSince) in the last AGE: a whole
                         number > 0 and one unit, m h d w (90m, 12h, 1d, 2w);
                         anything else, or more than a time.Duration holds
                         (~292 years), exits 2. Implies -all. The cutoff
                         (now - AGE) is fixed at startup (Options.Since)
      -out DIR           copy destination for marked files (Enter, and on quit)
      -fullscreen        start fullscreen
      -sidebar=false     start with sidebar hidden
      -version

Exit 2 with a one-line stderr message for a bad flag, including an -out
path that fileops.CheckWritable rejects (checked before the window opens:
it must be a directory the user can write to and enter, or be missing
below one, since the first copy creates it; access(2), so nothing is
written and a network mount may still fail at copy time; an existing
directory may hold files, which are never overwritten). Exit 1 when scan.Prepare fails (a path
that does not exist, an unreadable directory, an unreadable stdin), or
when the exit copy to -out fails. That nothing is viewable is only known once the
window is open: it then shows "no images" and quitting exits 0. Decode failures are not fatal. Stdout
carries only the marked paths printed at exit.

## Build

    go build -tags wayland -o pix .     # Omarchy / Hyprland (native Wayland)
    go build -o pix .                   # X11 (also works under XWayland)

Makefile with `make`, `make x11`, `make test`, `make install` (~/.local/bin).
Keep `go vet ./...` clean. gofmt everything.
