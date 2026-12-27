package main

// The desktop widget: a small frameless window with the battery of connected Bluetooth devices. It sits on the desktop
// (behind other windows, visible after Win+D), can be dragged, and has a right-click menu. Drawn with plain GDI.

import (
	"context"
	"encoding/json"
	"net/http"
	"runtime"
	"strconv"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	procRegisterClassExW    = user32.NewProc("RegisterClassExW")
	procCreateWindowExW     = user32.NewProc("CreateWindowExW")
	procDefWindowProcW      = user32.NewProc("DefWindowProcW")
	procGetMessageW         = user32.NewProc("GetMessageW")
	procTranslateMessage    = user32.NewProc("TranslateMessage")
	procDispatchMessageW    = user32.NewProc("DispatchMessageW")
	procShowWindow          = user32.NewProc("ShowWindow")
	procSetWindowPos        = user32.NewProc("SetWindowPos")
	procGetWindowRect       = user32.NewProc("GetWindowRect")
	procGetClientRect       = user32.NewProc("GetClientRect")
	procInvalidateRect      = user32.NewProc("InvalidateRect")
	procBeginPaint          = user32.NewProc("BeginPaint")
	procEndPaint            = user32.NewProc("EndPaint")
	procFillRect            = user32.NewProc("FillRect")
	procDrawTextW           = user32.NewProc("DrawTextW")
	procSetLayeredAttrs     = user32.NewProc("SetLayeredWindowAttributes")
	procGetDpiForWindow     = user32.NewProc("GetDpiForWindow")
	procSystemParametersW   = user32.NewProc("SystemParametersInfoW")
	procMonitorFromRect     = user32.NewProc("MonitorFromRect")
	procSetWinEventHook     = user32.NewProc("SetWinEventHook")
	procGetClassNameW       = user32.NewProc("GetClassNameW")
	procCreatePopupMenu     = user32.NewProc("CreatePopupMenu")
	procAppendMenuW         = user32.NewProc("AppendMenuW")
	procTrackPopupMenu      = user32.NewProc("TrackPopupMenu")
	procDestroyMenu         = user32.NewProc("DestroyMenu")
	procGetCursorPos        = user32.NewProc("GetCursorPos")
	procSetCapture          = user32.NewProc("SetCapture")
	procReleaseCapture      = user32.NewProc("ReleaseCapture")
	procSetForegroundWindow = user32.NewProc("SetForegroundWindow")
	procLoadCursorW         = user32.NewProc("LoadCursorW")
	procCreateSolidBrush    = gdi32.NewProc("CreateSolidBrush")
	procCreateFontW         = gdi32.NewProc("CreateFontW")
	procSetTextColor        = gdi32.NewProc("SetTextColor")
	procSetBkMode           = gdi32.NewProc("SetBkMode")
	procCreateRoundRectRgn  = gdi32.NewProc("CreateRoundRectRgn")
	procSetWindowRgn        = user32.NewProc("SetWindowRgn")
	dwmapi                  = windows.NewLazySystemDLL("dwmapi.dll")
	procDwmSetAttribute     = dwmapi.NewProc("DwmSetWindowAttribute")
)

const (
	hwndBottom, hwndTopmost, hwndNoTopmost         = uintptr(1), ^uintptr(0), ^uintptr(1)
	swpNoSize, swpNoMove, swpNoZOrder, swpNoActive = 0x1, 0x2, 0x4, 0x10

	wmPaint, wmClose, wmEraseBkgnd, wmPosChanging = 0x0F, 0x10, 0x14, 0x46
	wmMouseActivate, wmMouseMove, wmCaptureLost   = 0x21, 0x200, 0x215
	wmLDown, wmLUp, wmLDblClk, wmRUp              = 0x201, 0x202, 0x203, 0x205
	wmDpiChanged, wmRefresh                       = 0x2E0, 0x8001
	widgetWidth, widgetRow, widgetPad             = 270, 48, 10
)

type rect struct{ L, T, R, B int32 }

type point struct{ X, Y int32 }

type windowPos struct {
	Hwnd, After  uintptr
	X, Y, CX, CY int32
	Flags        uint32
}

type wndClassEx struct {
	Size, Style                        uint32
	WndProc                            uintptr
	ClsExtra, WndExtra                 int32
	Instance, Icon, Cursor, Background uintptr
	MenuName, ClassName                *uint16
	IconSm                             uintptr
}

type winMsg struct {
	Hwnd           uintptr
	Message        uint32
	WParam, LParam uintptr
	Time           uint32
	X, Y           int32
	Private        uint32
}

type paintStruct struct {
	HDC         uintptr
	Erase       int32
	Paint       rect
	Restore     int32
	IncUpdate   int32
	RgbReserved [32]byte
}

type widgetItem struct {
	BTDevice
	peer string // machine it belongs to, "" = this PC
}

type desktopWidget struct {
	srv      *Server
	onToggle func(bool)
	kick     chan struct{}

	mu    sync.Mutex
	items []widgetItem
	note  string // shown when there is nothing to list, or the result of a menu command
	hwnd  uintptr

	// window thread only
	raised bool // the desktop is in front, so the widget is too
	moving bool // being dragged: leave its position alone
	moved  bool
	grab   point // where in the window it is held
}

func newDesktopWidget(srv *Server, onToggle func(bool)) *desktopWidget {
	return &desktopWidget{srv: srv, onToggle: onToggle, kick: make(chan struct{}, 1)}
}

func (w *desktopWidget) refresh() {
	select {
	case w.kick <- struct{}{}:
	default:
	}
}

func (w *desktopWidget) setOn(on bool) {
	w.srv.cfg.setWidget(func(c *WidgetConfig) { c.Off = !on })
	w.onToggle(on)
	w.refresh()
	w.post(wmRefresh)
}

func (w *desktopWidget) post(msg uintptr) {
	w.mu.Lock()
	h := w.hwnd
	w.mu.Unlock()
	if h != 0 {
		procPostMessageW.Call(h, msg, 0, 0)
	}
}

// run owns the window; it never returns.
func (w *desktopWidget) run() {
	runtime.LockOSThread()
	cls, _ := windows.UTF16PtrFromString("kiteWidget")
	cur, _, _ := procLoadCursorW.Call(0, 32512) // arrow
	wc := wndClassEx{Style: 8 /* double clicks */, WndProc: syscall.NewCallback(w.wndProc), ClassName: cls, Cursor: cur}
	wc.Size = uint32(unsafe.Sizeof(wc))
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	title, _ := windows.UTF16PtrFromString("kite Bluetooth battery")
	const popup, exStyle = 0x80000000, 0x80 | 0x08000000 | 0x80000 // tool window (no taskbar button), no activate, layered
	h, _, err := procCreateWindowExW.Call(exStyle, uintptr(unsafe.Pointer(cls)), uintptr(unsafe.Pointer(title)), popup, 0, 0, 10, 10, 0, 0, 0, 0)
	if h == 0 {
		logf("widget: %v", err)
		return
	}
	procSetLayeredAttrs.Call(h, 0, 238, 2)
	w.mu.Lock()
	w.hwnd = h
	w.mu.Unlock()
	const evForeground = 3
	procSetWinEventHook.Call(evForeground, evForeground, 0, syscall.NewCallback(func(_, _, fg, _, _, _, _ uintptr) uintptr {
		w.desktopInFront(isDesktop(fg))
		return 0
	}), 0, 0, 0)
	w.layout()
	go w.poll()
	var m winMsg
	for {
		if r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0); int32(r) <= 0 {
			return
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
}

func (w *desktopWidget) poll() {
	for {
		c := w.srv.cfg.widget()
		wait := 10 * time.Second
		if c.Off || !w.srv.cfg.bluetoothOn() {
			wait = time.Hour // until switched on
		} else {
			items, note := w.collect(c.All)
			w.mu.Lock()
			w.items, w.note = items, note
			w.mu.Unlock()
		}
		w.post(wmRefresh)
		select {
		case <-w.kick:
		case <-time.After(wait):
		}
	}
}

func (w *desktopWidget) collect(all bool) (items []widgetItem, note string) {
	add := func(st BTState, peer string) {
		for _, d := range st.Devices {
			if d.Paired && (d.Connected || all) {
				items = append(items, widgetItem{d, peer})
			}
		}
	}
	st := w.srv.bt.State(context.Background(), 5*time.Second)
	add(st, "")
	for _, p := range w.srv.cfg.peers() {
		if ps, err := peerBluetooth(p); err == nil {
			add(ps, p.Name)
		}
	}
	if len(items) == 0 {
		note = "No Bluetooth devices connected"
		if !st.On {
			note = "Bluetooth is off"
		}
	}
	return items, note
}

func peerBluetooth(p Peer) (st BTState, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", p.URL+"/v1/bluetooth", nil)
	if err != nil {
		return st, err
	}
	req.Header.Set("Authorization", "Bearer "+p.Token)
	resp, err := peerClient.Do(req)
	if err != nil {
		return st, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return st, errString(resp.Status)
	}
	return st, json.NewDecoder(resp.Body).Decode(&st)
}

// ---- window ----

func isDesktop(h uintptr) bool {
	var b [64]uint16
	procGetClassNameW.Call(h, uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)))
	c := windows.UTF16ToString(b[:])
	return c == "WorkerW" || c == "Progman"
}

// desktopInFront: Win+D puts the desktop above every normal window, the widget included, so go on top meanwhile.
func (w *desktopWidget) desktopInFront(yes bool) {
	if yes == w.raised {
		return
	}
	w.raised = yes
	w.restack()
}

func (w *desktopWidget) restack() {
	const f = swpNoMove | swpNoSize | swpNoActive
	if w.raised || w.srv.cfg.widget().Top {
		procSetWindowPos.Call(w.hwnd, hwndTopmost, 0, 0, 0, 0, f)
		return
	}
	procSetWindowPos.Call(w.hwnd, hwndNoTopmost, 0, 0, 0, 0, f)
	procSetWindowPos.Call(w.hwnd, hwndBottom, 0, 0, 0, 0, f)
}

func (w *desktopWidget) scale() func(int) int32 {
	dpi := uintptr(96)
	if procGetDpiForWindow.Find() == nil {
		if d, _, _ := procGetDpiForWindow.Call(w.hwnd); d != 0 {
			dpi = d
		}
	}
	return func(n int) int32 { return int32(n * int(dpi) / 96) }
}

// layout sizes the window to its rows, puts it in place and repaints.
func (w *desktopWidget) layout() {
	if w.moving {
		return
	}
	c := w.srv.cfg.widget()
	if c.Off || !w.srv.cfg.bluetoothOn() {
		procShowWindow.Call(w.hwnd, 0)
		return
	}
	s := w.scale()
	w.mu.Lock()
	rows := max(len(w.items), 1)
	w.mu.Unlock()
	cw, ch := s(widgetWidth), s(rows*widgetRow+widgetPad)
	var wa rect
	procSystemParametersW.Call(0x30, 0, uintptr(unsafe.Pointer(&wa)), 0) // SPI_GETWORKAREA
	x, y := wa.R-cw-s(16), wa.T+s(16)
	if c.X != nil && c.Y != nil {
		r := rect{int32(*c.X), int32(*c.Y), int32(*c.X) + cw, int32(*c.Y) + ch}
		if m, _, _ := procMonitorFromRect.Call(uintptr(unsafe.Pointer(&r)), 0); m != 0 { // still on a screen
			x, y = r.L, r.T
		}
	}
	procSetWindowPos.Call(w.hwnd, 0, uintptr(x), uintptr(y), uintptr(cw), uintptr(ch), swpNoZOrder|swpNoActive)
	round := uint32(2) // DWMWCP_ROUND, Windows 11
	if r, _, _ := procDwmSetAttribute.Call(w.hwnd, 33, uintptr(unsafe.Pointer(&round)), 4); r != 0 {
		rgn, _, _ := procCreateRoundRectRgn.Call(0, 0, uintptr(cw+1), uintptr(ch+1), uintptr(s(16)), uintptr(s(16)))
		procSetWindowRgn.Call(w.hwnd, rgn, 1)
	}
	procShowWindow.Call(w.hwnd, 4) // SW_SHOWNOACTIVATE
	w.restack()
	procInvalidateRect.Call(w.hwnd, 0, 0)
}

func (w *desktopWidget) wndProc(h, msg, wp uintptr, lp unsafe.Pointer) uintptr {
	switch msg {
	case wmPaint:
		w.paint(h)
		return 0
	case wmEraseBkgnd:
		return 1
	case wmClose: // Alt+F4: hide, keep kite running
		go w.setOn(false)
		return 0
	case wmRefresh, wmDpiChanged:
		w.layout()
		return 0
	case wmMouseActivate:
		return 3 // MA_NOACTIVATE: a click must not take the focus from a game or a text box
	case wmLDown:
		var p point
		var r rect
		procGetCursorPos.Call(uintptr(unsafe.Pointer(&p)))
		procGetWindowRect.Call(h, uintptr(unsafe.Pointer(&r)))
		w.moving, w.moved, w.grab = true, false, point{p.X - r.L, p.Y - r.T}
		procSetCapture.Call(h)
		return 0
	case wmMouseMove:
		if w.moving {
			var p point
			var r rect
			procGetCursorPos.Call(uintptr(unsafe.Pointer(&p)))
			procGetWindowRect.Call(h, uintptr(unsafe.Pointer(&r)))
			x, y := p.X-w.grab.X, p.Y-w.grab.Y
			if d := max(x-r.L, r.L-x, y-r.T, r.T-y); w.moved || d > 3 { // a click is not a drag
				w.moved = true
				procSetWindowPos.Call(h, 0, uintptr(x), uintptr(y), 0, 0, swpNoSize|swpNoZOrder|swpNoActive)
			}
		}
		return 0
	case wmLUp:
		procReleaseCapture.Call() // sends wmCaptureLost
		return 0
	case wmCaptureLost:
		if w.moving && w.moved {
			var r rect
			procGetWindowRect.Call(h, uintptr(unsafe.Pointer(&r)))
			x, y := int(r.L), int(r.T)
			w.srv.cfg.setWidget(func(c *WidgetConfig) { c.X, c.Y = &x, &y })
		}
		w.moving = false
		return 0
	case wmLDblClk:
		go openDashboard(dashboardURL(w.srv.cfg) + "#bluetooth")
		return 0
	case wmRUp:
		w.menu()
		return 0
	case wmPosChanging: // clicking or dragging must not bring it above other windows
		if p := (*windowPos)(lp); !w.raised && p.Flags&swpNoZOrder == 0 && p.After != hwndNoTopmost && !w.srv.cfg.widget().Top {
			p.After = hwndBottom
		}
	}
	r, _, _ := procDefWindowProcW.Call(h, msg, wp, uintptr(lp))
	return r
}

func (w *desktopWidget) menu() {
	m, _, _ := procCreatePopupMenu.Call()
	defer procDestroyMenu.Call(m)
	c := w.srv.cfg.widget()
	w.mu.Lock()
	items := append([]widgetItem(nil), w.items...)
	w.mu.Unlock()
	add := func(id int, label string, checked bool) {
		p, _ := windows.UTF16PtrFromString(label)
		fl := uintptr(0)
		if checked {
			fl = 8
		}
		procAppendMenuW.Call(m, fl, uintptr(id), uintptr(unsafe.Pointer(p)))
	}
	n := 0
	for i, d := range items {
		if d.peer == "" && d.CanDisconnect {
			add(100+i, "Disconnect "+d.Name, false)
			n++
		} else if d.peer == "" && d.CanConnect {
			add(100+i, "Connect "+d.Name, false)
			n++
		}
	}
	if n > 0 {
		procAppendMenuW.Call(m, 0x800, 0, 0)
	}
	add(1, "Open kite", false)
	add(2, "Refresh", false)
	add(3, "Show devices that are not connected", c.All)
	add(4, "Keep above other windows", c.Top)
	add(5, "Hide widget", false)
	var pt point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	procSetForegroundWindow.Call(w.hwnd) // or the menu would not close on a click elsewhere
	const returnCmd, rightButton = 0x100, 0x2
	id, _, _ := procTrackPopupMenu.Call(m, returnCmd|rightButton, uintptr(pt.X), uintptr(pt.Y), 0, w.hwnd, 0)
	switch {
	case id == 1:
		go openDashboard(dashboardURL(w.srv.cfg) + "#bluetooth")
	case id == 2:
		w.refresh()
	case id == 3:
		w.srv.cfg.setWidget(func(c *WidgetConfig) { c.All = !c.All })
		w.refresh()
	case id == 4:
		w.srv.cfg.setWidget(func(c *WidgetConfig) { c.Top = !c.Top })
		w.restack()
	case id == 5:
		go w.setOn(false)
	case id >= 100 && int(id)-100 < len(items):
		go w.toggle(items[id-100].BTDevice)
	}
}

func (w *desktopWidget) toggle(d BTDevice) {
	verb := "connect"
	if d.CanDisconnect {
		verb = "disconnect"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 28*time.Second)
	defer cancel()
	if err := w.srv.bt.Do(ctx, d.ID, verb); err != nil {
		showError("Couldn't " + verb + " " + d.Name + ":\n" + err.Error())
	}
	w.srv.bt.State(context.Background(), 0)
	w.refresh()
}

// ---- drawing ----

func rgb(c uint32) uintptr { return uintptr(c>>16&0xff | c&0xff00 | c&0xff<<16) }

var btGlyph = map[string]string{ // Segoe MDL2 Assets (Windows 10 and 11)
	"headset": "\uE95B", "headphones": "\uE7F6", "speaker": "\uE7F5", "mouse": "\uE962", "keyboard": "\uE92E", "gamepad": "\uE7FC",
	"pen": "\uE76D", "phone": "\uE8EA", "watch": "\uE916", "computer": "\uE977", "other": "\uE702",
}

func (w *desktopWidget) paint(h uintptr) {
	var ps paintStruct
	hdc, _, _ := procBeginPaint.Call(h, uintptr(unsafe.Pointer(&ps)))
	defer procEndPaint.Call(h, uintptr(unsafe.Pointer(&ps)))
	var rc rect
	procGetClientRect.Call(h, uintptr(unsafe.Pointer(&rc)))
	dc, _, _ := procCreateCompatibleDC.Call(hdc)
	defer procDeleteDC.Call(dc)
	bmp, _, _ := procCreateCompatibleBitmap.Call(hdc, uintptr(rc.R), uintptr(rc.B))
	defer procDeleteObject.Call(bmp)
	oldBmp, _, _ := procSelectObject.Call(dc, bmp)
	defer procSelectObject.Call(dc, oldBmp)

	s := w.scale()
	fill := func(r rect, c uint32) {
		b, _, _ := procCreateSolidBrush.Call(rgb(c))
		procFillRect.Call(dc, uintptr(unsafe.Pointer(&r)), b)
		procDeleteObject.Call(b)
	}
	font := func(px, weight int, face string) uintptr {
		f, _ := windows.UTF16PtrFromString(face)
		const cleartype = 5
		r, _, _ := procCreateFontW.Call(uintptr(-s(px)), 0, 0, 0, uintptr(weight), 0, 0, 0, 1, 0, 0, cleartype, 0, uintptr(unsafe.Pointer(f)))
		return r
	}
	name, small, icons := font(14, 600, "Segoe UI"), font(11, 400, "Segoe UI"), font(20, 400, "Segoe MDL2 Assets")
	defer func() {
		for _, f := range []uintptr{name, small, icons} {
			procDeleteObject.Call(f)
		}
	}()
	const left, right, center = 0x0, 0x2, 0x1
	text := func(t string, r rect, f uintptr, c uint32, align uintptr) {
		p, err := windows.UTF16FromString(t)
		if err != nil {
			return
		}
		old, _, _ := procSelectObject.Call(dc, f)
		procSetTextColor.Call(dc, rgb(c))
		const vcenter, single, ellipsis, noprefix = 0x4, 0x20, 0x8000, 0x800
		procDrawTextW.Call(dc, uintptr(unsafe.Pointer(&p[0])), ^uintptr(0), uintptr(unsafe.Pointer(&r)), align|vcenter|single|ellipsis|noprefix)
		procSelectObject.Call(dc, old)
	}
	procSetBkMode.Call(dc, 1)
	const bg, fg, dim, track = 0x121A2B, 0xE6EBF5, 0x8B97B0, 0x24304A
	fill(rc, bg)

	w.mu.Lock()
	items, note := append([]widgetItem(nil), w.items...), w.note
	w.mu.Unlock()
	if len(items) == 0 {
		if note == "" {
			note = "Looking for Bluetooth devices…"
		}
		text(btGlyph["other"], rect{s(8), 0, s(44), rc.B}, icons, dim, center)
		text(note, rect{s(50), 0, rc.R - s(8), rc.B}, small, dim, left)
	}
	for i, d := range items {
		y := s(widgetPad/2 + i*widgetRow)
		at := func(l, t, r, b int) rect { return rect{s(l), y + s(t), rc.R - s(r), y + s(b)} }
		color := uint32(fg)
		if !d.Connected {
			color = dim
		}
		g := btGlyph[d.Kind]
		if g == "" {
			g = btGlyph["other"]
		}
		text(g, rect{s(8), y, s(44), y + s(widgetRow)}, icons, color, center)
		label := d.Name
		if d.peer != "" {
			label += " · " + d.peer
		}
		text(label, at(50, 5, 62, 27), name, color, left)
		if d.Battery == nil {
			t := "Battery not reported"
			if !d.Connected {
				t = "Not connected"
			}
			text(t, at(50, 26, 12, 42), small, dim, left)
			continue
		}
		p, bar := *d.Battery, uint32(0x34D399)
		switch {
		case p <= 20:
			bar = 0xF87171
		case p <= 40:
			bar = 0xFBBF24
		}
		if !d.Connected {
			bar = dim
		}
		pc := rect{rc.R - s(62), y + s(5), rc.R - s(12), y + s(27)}
		text(strconv.Itoa(p)+"%", pc, name, bar, right)
		tr := at(50, 32, 12, 37)
		fill(tr, track)
		tr.R = tr.L + (tr.R-tr.L)*int32(p)/100
		fill(tr, bar)
	}
	procBitBlt.Call(hdc, 0, 0, uintptr(rc.R), uintptr(rc.B), dc, 0, 0, 0x00CC0020)
}
