package app

import (
	"bytes"
	"image"
	"image/png"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/e1roy/stage_manager_for_windows/internal/catalog"
	"github.com/e1roy/stage_manager_for_windows/internal/settings"
	"github.com/e1roy/stage_manager_for_windows/internal/winapi"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	xdraw "golang.org/x/image/draw"
)

// cardStillHeight is the most pixels a sidebar card needs of a window's height
// (2.5x-3x supersampled for 80-120px cards while cutting bitmap RAM ~68% vs 640px).
// lowFlightHeight keeps Low-quality flight animations at true 640P.
// idleFlightTTL evicts full-resolution flight bitmaps after inactivity so RAM
// stays lean while hover prefetch and switch capture stay sharp at configured quality.
const (
	cardStillHeight = 360
	liveCardHeight  = 360
	lowFlightHeight = 640
	idleFlightTTL   = 25 * time.Second
)

// flyBudgets bound the memory the stills flights draw take, by quality.
var flyBudgets = map[settings.Quality]int{
	settings.Low:    32 << 20,
	settings.Medium: 64 << 20,
	settings.High:   128 << 20,
}

// stillHeight is how tall a window's flight still is for the chosen quality:
// 640P for Low, up to 1080P for Medium, and full native monitor pixels for High.
// When light is true on a HiDPI display (>100% scale), it scales down to DIPs.
func stillHeight(h winapi.HWND, q settings.Quality, light bool) int {
	if q == settings.Low {
		return lowFlightHeight
	}
	height := 0
	if r := winapi.FrameBounds(h); r.H() > 0 {
		height = int(r.H())
	}
	mon := winapi.MonitorInfo(winapi.MonitorFromWindow(h))
	if mon.Monitor.H() > 0 {
		height = min(height, int(mon.Monitor.H()))
	}
	if scale := mon.Scale(); light && scale > 1 {
		height = max(int(float64(height)/scale), lowFlightHeight)
	}
	if q == settings.Medium && height > 1080 {
		height = 1080
	}
	if height <= 0 {
		height = lowFlightHeight
	}
	return height
}

// still is a picture of a window, taken when it last showed: one the size
// its card draws, and one the size the window flies at.
type still struct {
	card *ui.Bitmap
	fly  *ui.Bitmap // the same as card while the window is a card's size
	// flyBytes is what fly takes in memory, counted only while it is a
	// picture of its own.
	flyBytes int
	// flyDirty marks that card was refreshed by a lightweight background poll
	// and fly should be re-captured at full animation quality before flying.
	flyDirty bool
	at       time.Time
}

// media holds the pictures the strips show: stills of windows and icons of
// apps. It lives on the main thread; captures run on goroutines.
type media struct {
	stills  map[winapi.HWND]*still
	pending map[winapi.HWND]bool
	tried   map[winapi.HWND]time.Time
	icons   map[string]*ui.Bitmap // by app
	sem     chan struct{}
	// shoot takes a still; winapi.Capture, or a stand-in in tests.
	shoot func(h winapi.HWND, maxHeight int) *image.RGBA
	// skip, when set, reports windows that should not be re-captured right now
	// (such as stubborn parked windows hidden via an empty 0x0 region).
	skip     func(h winapi.HWND) bool
	flyBytes int // what all the flight pictures take, against budget
	budget   int
	quality  settings.Quality
	// full takes every still above 640P (1080P or Native), so that windows
	// fly out of and into the stage at the configured animation quality.
	full bool
	// light takes the stills windows fly with at the size they show in
	// DIPs (settings.LightFlights).
	light       bool
	lastReclaim time.Time
	reclaiming  atomic.Bool
}

func newMedia() *media {
	m := &media{
		stills:  map[winapi.HWND]*still{},
		pending: map[winapi.HWND]bool{},
		tried:   map[winapi.HWND]time.Time{},
		icons:   map[string]*ui.Bitmap{},
		// A few at a time: each asks an app to draw itself.
		sem:   make(chan struct{}, 3),
		shoot: winapi.Capture,
	}
	m.apply(settings.Default())
	return m
}

// apply takes what the settings say of the stills: how sharp flights are
// and how much memory their stills may take, a lower budget letting go of
// what is over it at once. Stills taken before keep their size until they
// are taken again.
func (m *media) apply(s settings.Settings) {
	q := s.Normalize().Quality
	m.quality = q
	m.budget = flyBudgets[q]
	m.full = q == settings.Medium || q == settings.High
	m.light = s.LightFlights
	m.trim()
}

func (m *media) still(h winapi.HWND) *still { return m.stills[h] }

// needsFlightCapture reports whether window h lacks an up-to-date flight bitmap
// matching the current animation quality.
func (m *media) needsFlightCapture(h winapi.HWND) bool {
	st := m.stills[h]
	if st == nil {
		return true
	}
	if st.flyDirty {
		return true
	}
	return m.full && (st.fly == nil || st.fly == st.card)
}

// preview takes fresh stills of the windows of a card the pointer rests on,
// aligned with the configured switch animation quality (640P / 1080P / Native),
// updating both the card thumbnail and the flight bitmap before a click lands.
func (m *media) preview(ws []catalog.Window, redraw func()) {
	var hs []winapi.HWND
	for _, w := range ws {
		if w.Iconic || (m.skip != nil && m.skip(w.HWND)) {
			continue
		}
		st := m.stills[w.HWND]
		needQuality := m.needsFlightCapture(w.HWND)
		staleOnHover := st != nil && time.Since(st.at) > 2*time.Second && time.Since(m.tried[w.HWND]) > 2*time.Second
		if !needQuality && !staleOnHover {
			continue
		}
		if time.Since(m.tried[w.HWND]) < 1200*time.Millisecond {
			continue
		}
		hs = append(hs, w.HWND)
	}
	if len(hs) == 0 {
		return
	}
	m.capture(hs, m.full, 2*time.Second, redraw)
}

// shot is a capture on its way to the main thread: the picture the window
// shows and the smaller one its card draws, which is the same picture while
// the window is a card's size.
type shot struct {
	h        winapi.HWND
	img      *image.RGBA
	card     *image.RGBA
	cardOnly bool
}

// capture takes stills of windows on goroutines and calls done on the main
// thread once all are in, or after timeout, so that a window that does not
// answer cannot hold up a switch; stills arriving later still reach the
// strip. A full capture is the size the window shows at, for a flight into
// the stage; the others are a card's size, which a window flying out shrinks
// into and a flight back in grows from.
//
// A window already being captured is not asked again: a second capture
// would only wait behind the first. Nor is one whose app hangs: the
// capture would wait on it, holding one of the few slots, and every switch
// away from it would take another until none was left for the others.
func (m *media) capture(hs []winapi.HWND, full bool, timeout time.Duration, done func()) {
	hs = slices.DeleteFunc(slices.Clone(hs), func(h winapi.HWND) bool {
		return m.pending[h] || (m.skip != nil && m.skip(h)) || winapi.IsHung(h)
	})
	if len(hs) == 0 {
		if done != nil {
			done()
		}
		return
	}
	// Read here: the goroutines must not touch the media.
	full = full || m.full
	quality, light, shoot := m.quality, m.light, m.shoot
	if full && quality == settings.Low {
		quality = settings.Medium
	}
	// Some apps flash when asked to draw themselves: a capture nobody
	// expected is worth seeing in the log.
	debugf("capture %x full=%v quality=%s", hs, full, quality)
	var mu sync.Mutex
	var got []shot
	var wg sync.WaitGroup
	for _, h := range hs {
		m.pending[h] = true
		m.tried[h] = time.Now()
		wg.Add(1)
		go func() {
			defer wg.Done()
			m.sem <- struct{}{}
			height := cardStillHeight
			if full {
				height = stillHeight(h, quality, light)
			}
			img := shoot(h, height)
			<-m.sem
			card := img
			if img != nil && img.Rect.Dy() > cardStillHeight {
				card = shrink(img, cardStillHeight)
			}
			mu.Lock()
			got = append(got, shot{h: h, img: img, card: card})
			mu.Unlock()
		}()
	}
	drain := func() []shot {
		mu.Lock()
		defer mu.Unlock()
		out := got
		got = nil
		return out
	}
	finished := make(chan struct{})
	go func() { wg.Wait(); close(finished) }()
	go func() {
		select {
		case <-finished:
		case <-time.After(timeout):
		}
		first := drain()
		post(func() {
			m.take(first)
			if done != nil {
				done()
			}
		})
		<-finished
		if late := drain(); len(late) > 0 {
			post(func() { m.take(late) })
		}
	}()
}

// captureCard refreshes sidebar card thumbnails directly at liveCardHeight in
// GDI without allocating full-resolution 1080p/4K bitmaps, marking flyDirty so
// hovering or switching upgrades the flight image to the configured quality.
func (m *media) captureCard(hs []winapi.HWND, done func()) {
	hs = slices.DeleteFunc(slices.Clone(hs), func(h winapi.HWND) bool {
		return m.pending[h] || (m.skip != nil && m.skip(h)) || winapi.IsHung(h)
	})
	if len(hs) == 0 {
		if done != nil {
			done()
		}
		return
	}
	shoot := m.shoot
	var mu sync.Mutex
	var got []shot
	var wg sync.WaitGroup
	for _, h := range hs {
		m.pending[h] = true
		m.tried[h] = time.Now()
		wg.Add(1)
		go func() {
			defer wg.Done()
			m.sem <- struct{}{}
			img := shoot(h, liveCardHeight)
			<-m.sem
			mu.Lock()
			got = append(got, shot{h: h, img: img, card: img, cardOnly: true})
			mu.Unlock()
		}()
	}
	go func() {
		wg.Wait()
		mu.Lock()
		all := got
		mu.Unlock()
		post(func() {
			m.take(all)
			if done != nil {
				done()
			}
		})
	}()
}

// take keeps captured pictures as bitmaps. Main thread.
func (m *media) take(shots []shot) {
	for _, s := range shots {
		delete(m.pending, s.h)
		if s.img == nil {
			continue
		}
		st := m.stills[s.h]
		if st == nil {
			st = &still{}
			m.stills[s.h] = st
		}
		m.flyBytes -= st.flyBytes
		st.flyBytes = 0
		// The flight's picture may be the card's one; a new one must not
		// take the card's bitmap over.
		if st.fly == st.card {
			st.fly = nil
		}
		put(&st.card, s.card)
		if s.cardOnly || s.card == s.img {
			st.fly = st.card
			st.flyDirty = s.cardOnly && m.full
		} else {
			put(&st.fly, s.img)
			w, h := st.fly.Size()
			st.flyBytes = w * h * 4
			st.flyDirty = false
		}
		m.flyBytes += st.flyBytes
		st.at = time.Now()
		// Right away, so that a batch of captures never holds more than
		// the budget at once.
		m.trim()
	}
}

// put gives *bmp the picture, reusing the bitmap when it is the right size.
func put(bmp **ui.Bitmap, img *image.RGBA) {
	if *bmp != nil {
		if w, h := (*bmp).Size(); w == img.Rect.Dx() && h == img.Rect.Dy() {
			(*bmp).Update(img)
			return
		}
	}
	*bmp = ui.NewBitmap(img)
}

// shrink returns img scaled down to height pixels tall.
func shrink(img *image.RGBA, height int) *image.RGBA {
	w := max(1, int(float64(img.Rect.Dx())*float64(height)/float64(img.Rect.Dy())))
	small := image.NewRGBA(image.Rect(0, 0, w, height))
	xdraw.ApproxBiLinear.Scale(small, small.Rect, img, img.Rect, xdraw.Over, nil)
	return small
}

// trim drops the flight pictures used longest ago once they take more
// memory than the budget allows; those windows fly to the stage at their
// card's size, which is less sharp.
func (m *media) trim() {
	for m.flyBytes > m.budget {
		var oldest *still
		for _, st := range m.stills {
			if st.flyBytes > 0 && (oldest == nil || st.at.Before(oldest.at)) {
				oldest = st
			}
		}
		if oldest == nil {
			return
		}
		oldest.fly = oldest.card
		oldest.flyDirty = m.full
		m.flyBytes -= oldest.flyBytes
		oldest.flyBytes = 0
	}
}

// evictIdleFlights drops full-resolution flight bitmaps that have been idle
// for at least idleFlightTTL, keeping their lightweight card thumbnails intact.
// Hover prefetch and switch captures automatically re-capture at configured
// quality whenever the user interacts with the card again.
func (m *media) evictIdleFlights(now time.Time) int {
	freed := 0
	for _, st := range m.stills {
		if st.flyBytes > 0 && now.Sub(st.at) >= idleFlightTTL {
			st.fly = st.card
			st.flyDirty = m.full
			m.flyBytes -= st.flyBytes
			freed += st.flyBytes
			st.flyBytes = 0
		}
	}
	if freed > 0 && now.Sub(m.lastReclaim) >= 30*time.Second && m.reclaiming.CompareAndSwap(false, true) {
		m.lastReclaim = now
		go func() {
			defer m.reclaiming.Store(false)
			runtime.GC()
			debug.FreeOSMemory()
		}()
	}
	return freed
}

// pruneIcons drops cached icon bitmaps for windows/profiles no longer present.
func (m *media) pruneIcons(ws []catalog.Window) {
	if len(m.icons) == 0 || len(ws) == 0 {
		return
	}
	keep := make(map[string]bool, len(ws))
	for _, w := range ws {
		keep[iconKey(w)] = true
	}
	for k := range m.icons {
		if !keep[k] {
			delete(m.icons, k)
		}
	}
}

// forget drops what is kept of windows that are gone.
func (m *media) forget(alive map[winapi.HWND]bool) {
	for h, st := range m.stills {
		if !alive[h] {
			m.flyBytes -= st.flyBytes
			delete(m.stills, h)
		}
	}
	for h := range m.tried {
		if !alive[h] {
			delete(m.tried, h)
		}
	}
	// A capture still on its way for a window gone is no longer waited
	// for; what it brings is dropped with the next forget.
	for h := range m.pending {
		if !alive[h] {
			delete(m.pending, h)
		}
	}
}

// iconKey is what the icon of a window's app is kept by: its program/profile
// key plus any window-specific icon resource or dynamic badged HICON handle.
func iconKey(w catalog.Window) string {
	base := w.Program
	if base == "" {
		base = w.App
	}
	if w.IconRes != "" {
		return base + "|res:" + w.IconRes
	}
	if w.CustomIcon != 0 {
		return base + "|hicon:" + strconv.FormatUint(uint64(w.CustomIcon), 16)
	}
	return base
}

// cachedIcon returns the icon of a window's app if it is loaded.
func (m *media) cachedIcon(w catalog.Window) *ui.Bitmap { return m.icons[iconKey(w)] }

// icon returns the icon of an app, loading it on first use. Main thread:
// the shell draws icons there, in a few milliseconds each.
func (m *media) icon(w catalog.Window) *ui.Bitmap {
	key := iconKey(w)
	if b, ok := m.icons[key]; ok {
		return b
	}
	var img *image.NRGBA
	// 1. Per-window RelaunchIconResource (e.g. Chrome/Edge profile .ico with
	// profile badge or PWA icon) matches the exact native taskbar icon at 256px.
	if w.IconRes != "" {
		img = winapi.ExtractIconResource(w.IconRes, 256)
		if img == nil {
			if p, _ := winapi.ParseIconResource(w.IconRes); p != "" {
				img = shellIcon(p)
			}
		}
	}
	// 2. Dynamic per-window WM_SETICON override (e.g. fingerprint browsers
	// drawing [1] / [3] profile badges or dynamic profile avatars).
	if img == nil && w.CustomIcon != 0 {
		img = winapi.CustomWindowIcon(w.HWND)
	}
	// 3. A packaged app, as Calculator or Photos, keeps its icon among its
	// package's assets: its executable holds none, and the shell then draws
	// the generic one for programs.
	if img == nil {
		id := winapi.PackageAppID(w.PID)
		if id == "" && w.Exe == "" {
			id = w.AppID
			if id == "" {
				id = winapi.WindowAppID(w.HWND)
			}
		}
		if id != "" {
			img = shellIcon(`shell:AppsFolder\` + id)
		}
	}
	if img == nil && w.Exe != "" {
		// The program's own icon, drawn from its largest image: the shell
		// would put that of an app with no large one, as Q-Dir, small in
		// the middle of a tile.
		img = winapi.FileIcon(w.Exe, 256)
		if img == nil {
			img = shellIcon(w.Exe)
		}
	}
	if img == nil {
		img = winapi.WindowIcon(w.HWND)
	}
	var b *ui.Bitmap
	if img != nil {
		b = ui.NewBitmap(trimIcon(img))
	}
	if len(m.icons) > 256 {
		clear(m.icons)
	}
	m.icons[key] = b
	return b
}

// shellIcon returns the icon Explorer shows for a file or a shell item at
// 256 pixels, or nil.
func shellIcon(path string) *image.NRGBA {
	data, err := mygo.Shell.FileIcon(path, 256)
	if err != nil {
		return nil
	}
	d, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil
	}
	return toNRGBA(d)
}
