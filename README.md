# pix

A deliberately small image viewer for Linux, written in Go with Fyne. One
binary, no config file, meant to be launched from a terminal.

    pix                     # view the images in the current directory
    pix --all               # ... and in all its subdirectories
    pix photo.jpg           # start at photo.jpg, page through its siblings
    pix ~/Pictures          # view a directory
    pix --all ~/Pictures    # view a directory tree
    pix a.png b.jpg c.webp  # view exactly these files
    pix a.jpg b.jpg somedir # these files, then somedir's images
    pix --all a.jpg somedir # same, with somedir's subdirectories too
    find . -name '*.jpg' | pix -        # view the paths read from stdin
    pix --sort date ~/DCIM   # in the order the pictures were taken
    pix --shuffle --all ~/Pictures  # the whole tree in random order
    pix --since 1d ~/Pictures       # only pictures added in the last day, whole tree
    pix --all --out ../keep  # cull: mark keepers with m, they are copied to ../keep

Files are detected by content, not extension, so PDFs, videos and misnamed
files never show up in the list. Formats: JPEG (with EXIF orientation), PNG,
GIF, WebP, TIFF, BMP, HEIC, AVIF, JPEG XL, and camera raw files: Canon CR2
and CR3, Sony ARW, Nikon NEF, DNG, Pentax PEF, Olympus ORF, Panasonic RW2,
Fujifilm RAF.
Animated GIF, WebP and PNG (APNG) files play, looping as the file says
(forever, or a set number of times, stopping on the last frame); zooming,
panning and rotating work while they play. An animation whose frames
would take more than 512 MB of memory is shown still, as its first frame.
Animated AVIF and JPEG XL files are not played.
Of a raw file pix shows the largest JPEG preview the camera embedded in it,
turned by the raw file's orientation; it does not develop the sensor data.
That preview is full size for most cameras but smaller for some (older
Sony bodies 1616×1080, Panasonic 1920×1440, Olympus 3200×2400, Fujifilm
4416×2944, some phone DNGs about 1280×960), so the status bar says
`1616×1080 ARW preview` rather than just the size. A raw file without any
JPEG preview shows an error (or, for a DNG, its small RGB thumbnail).
Big or slow (network) directories open immediately and the list fills in
while they are read.

## Keys

| Key                              | Action                                   |
|----------------------------------|------------------------------------------|
| PageDown, Space, Right, Down, n  | next image                               |
| PageUp, Backspace, Left, Up, p   | previous image                           |
| Home / End                       | first / last image                       |
| f                                | toggle fullscreen (enters in fit mode)   |
| z                                | 1:1 pixels (in fullscreen also hides the status bar until x) |
| x                                | fit to window / screen, enlarging small images (until z or zoom) |
| + / = / -                        | zoom in / out                            |
| [ / ]                            | rotate 90° left / right (view only; remembered per photo for the session) |
| Ctrl+C                           | copy image to clipboard (as displayed; scaled down if over 15 MB) |
| Ctrl+Alt+C                       | copy image to clipboard at full size, however large |
| Ctrl+Shift+C                     | copy file path to clipboard              |
| Tab, b                           | toggle the file list                     |
| r                                | rescan the directory                     |
| m                                | mark / unmark the image (★)              |
| Enter                            | copy the marked images to the `--out` directory |
| Delete                           | press twice (within 1.5 s) to move the file to the trash |
| Shift+Delete                     | delete the file permanently (asks first) |
| l                                | lock the view: zoom, position and rotation stay when changing image |
| o                                | open the file in another program (`$PIX_OPEN`, else `xdg-open`) |
| ?, F1                            | show the keys (any key closes them)      |
| Escape                           | leave fullscreen, or quit                |
| q                                | quit                                     |

Mouse: wheel zooms around the cursor, left-drag pans, Shift+left-drag pans
four times faster, double-click toggles fit (as `x`) and 1:1.

pix starts out fitting pictures to the window, but never larger than their real
size, so a small picture is shown 1:1. `x` fits it to the window (or the
screen, in fullscreen) even if that means enlarging it; that stays on for the
following pictures, and through resizing, rotating and fullscreen, until `z`
or a zoom.

With `--all`, a directory's own pictures come first, then each
subdirectory in name order, so pictures from one directory stay together.
Hidden files and directories are skipped, and symlinked directories are not
followed. The file list shows each picture's name with its directory (relative
to the starting directory, or to the current directory for a list of paths)
on a second line; the title and status bar show the same path.

The directory (or with `--all` the whole tree, up to 2000 directories) is
watched, so files that appear or vanish show up without a restart. A list of
paths is not watched; `r` re-checks it.

The status bar shows the path, position, `since 1d` when `--since` limits
the list, size, the date the picture was
taken (when its EXIF has one), zoom and rotation, plus "lock" while the view
is locked and how many images are marked.

## Marking and culling

`m` marks the current image (★ in the list and the status bar). With
`--out DIR`, `Enter` copies the marked images there; files are never
overwritten (an identical file already there is skipped, a different one
with the same name gets `name-2.jpg`), and modification times are kept.
The directory is created on the first copy; if the path is a file, or you
cannot write there, pix refuses to start.
A JPEG you rotated with `[` / `]` is copied with its EXIF orientation set,
so it opens the way you turned it; this is lossless (only that tag
changes, the image data is copied byte for byte). Other formats, raw files
included, are copied as they are, and the status line says so.
When pix quits (q, Escape, or closing the window) any marked images not
copied yet are copied too, then the marked paths are printed to stdout, one
per line, in list order, so they can be piped:

    pix --all --out ../keep             # copy the keepers
    pix . | xargs -d '\n' -r gimp       # open the marked ones in GIMP
    pix --sort date . > picks.txt       # just remember them

Nothing else is ever written to stdout. `Delete`, pressed twice, moves the
current file to the desktop trash (restorable from the file manager).
`Shift+Delete` deletes it permanently, after you confirm (`Enter` or the
Delete button; `Escape` or Cancel keeps it).

## Flags

Flags go before the paths (`pix --all dir`, not `pix dir --all`). A single
`-` as the path reads the list of paths from stdin, one per line.

    --all               include subdirectories, recursively
    --sort name|mtime|date
                        sort order (default name, natural order: img2 < img10;
                        mtime and date sort the whole tree with --all; date is
                        the EXIF date taken, files without one use mtime)
    --shuffle           random order, new on every run; shuffles the whole
                        tree with --all and the whole list of paths
                        (instead of --sort)
    --since AGE         only pictures created in the last AGE: a number and
                        m, h, d or w (minutes, hours, days, weeks), like 90m,
                        12h, 1d, 2w; implies --all
    --out DIR           where Enter (and quitting) copies the marked images
    --fullscreen        start fullscreen
    --sidebar=false     start with the file list hidden
    --version

A single dash works too (`-all`).

`--since` goes by the file's creation time on disk (when it was copied or
saved there), not the date the picture was taken. Where the filesystem does
not record one (sshfs, for one, and anything but Linux) the modification
time is used instead. Named files and lists of paths are filtered too. The
cutoff is fixed when pix starts, so nothing drops out of the list while you
look, and new pictures still turn up in a watched directory.

## Download

Prebuilt Linux x86-64 binaries are on the
[releases page](https://github.com/vniksic/pix/releases). Unpack and run:

    tar xzf pix-*-linux-amd64.tar.gz    # unpacks into pix/
    pix/pix ~/Pictures

It needs only what every Linux desktop already has: libc, libGL,
libwayland-client, libX11 and libffi. For clipboard copy install
`wl-clipboard` (Wayland) or `xclip` (X11).

## Build

Needs Go 1.26 (the toolchain downloads itself if older), a C compiler, and
the usual GL/X11/Wayland headers (on Debian: `libgl-dev libegl-dev
libx11-dev libxcursor-dev libxrandr-dev libxinerama-dev libxi-dev
libxxf86vm-dev libxkbcommon-dev libwayland-dev`).
On Arch: `base-devel go mesa libx11 libxcursor libxrandr libxinerama
libxi libxkbcommon wayland`.

    make            # builds ./pix (Wayland and X11 in one binary)
    make test
    make install    # copies to ~/.local/bin

The binary links only libc, libGL, libwayland-client, libX11 and libffi,
all present on any Linux desktop, so it can be copied between machines.

Clipboard copy uses `wl-copy` on Wayland and `xclip` on X11; install
`wl-clipboard` or `xclip` if Ctrl+C reports no backend. The image goes
over as PNG; when that would exceed 15 MB (WhatsApp Web, for one, refuses
pastes of 16 MB or more) it is scaled down until it fits, and the status
bar says so. Ctrl+Alt+C always copies the full size.

Fyne picks Wayland when `WAYLAND_DISPLAY` is set and X11 otherwise. Set
`FYNE_PLATFORM=x11` or `FYNE_PLATFORM=wayland` to force one.

Fullscreen on Hyprland (Wayland, Lua or hyprlang config) goes through
Hyprland's IPC socket, so it lands on the monitor the window is on;
elsewhere Fyne does it, which on other Wayland compositors always picks the
primary monitor.

## License

MIT, see LICENSE.
