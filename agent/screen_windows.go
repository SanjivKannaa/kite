//go:build windows

package main

import (
	"bytes"
	"errors"
	"image"
	"image/jpeg"
	"unsafe"

	"golang.org/x/image/draw"
	"golang.org/x/sys/windows"
)

const screenSupported = true

var (
	gdi32                      = windows.NewLazySystemDLL("gdi32.dll")
	procCreateCompatibleDC     = gdi32.NewProc("CreateCompatibleDC")
	procCreateCompatibleBitmap = gdi32.NewProc("CreateCompatibleBitmap")
	procSelectObject           = gdi32.NewProc("SelectObject")
	procBitBlt                 = gdi32.NewProc("BitBlt")
	procGetDIBits              = gdi32.NewProc("GetDIBits")
	procDeleteObject           = gdi32.NewProc("DeleteObject")
	procDeleteDC               = gdi32.NewProc("DeleteDC")

	procGetDC                         = user32.NewProc("GetDC")
	procReleaseDC                     = user32.NewProc("ReleaseDC")
	procGetSystemMetrics              = user32.NewProc("GetSystemMetrics")
	procGetCursorInfo                 = user32.NewProc("GetCursorInfo")
	procGetIconInfo                   = user32.NewProc("GetIconInfo")
	procDrawIconEx                    = user32.NewProc("DrawIconEx")
	procSetProcessDpiAwarenessContext = user32.NewProc("SetProcessDpiAwarenessContext")
	procSetProcessDPIAware            = user32.NewProc("SetProcessDPIAware")
)

func init() {
	// Without this, Windows scaling (125 %, 150 %) makes GDI see a smaller, cropped desktop.
	if procSetProcessDpiAwarenessContext.Find() == nil {
		if r, _, _ := procSetProcessDpiAwarenessContext.Call(^uintptr(3)); r != 0 { // PER_MONITOR_AWARE_V2 (-4)
			return
		}
	}
	procSetProcessDPIAware.Call()
}

type bitmapInfoHeader struct {
	Size          uint32
	Width         int32
	Height        int32
	Planes        uint16
	BitCount      uint16
	Compression   uint32
	SizeImage     uint32
	XPelsPerMeter int32
	YPelsPerMeter int32
	ClrUsed       uint32
	ClrImportant  uint32
}

type bitmapInfo struct {
	Header bitmapInfoHeader
	Colors [1]uint32
}

type cursorInfo struct {
	Size   uint32
	Flags  uint32
	Cursor uintptr
	X, Y   int32
}

type iconInfo struct {
	IsIcon   int32
	XHotspot uint32
	YHotspot uint32
	Mask     uintptr
	Color    uintptr
}

var screenBuf []byte

// captureScreen grabs the desktop (all monitors, or the primary one) with GDI, draws the mouse pointer,
// scales it to at most maxW pixels wide and returns a JPEG. Exclusive-fullscreen games may come out black;
// borderless/windowed games are fine. The lock screen and UAC prompts can't be captured.
func captureScreen(maxW, quality int, primary bool) ([]byte, error) {
	var x, y, w, h int32
	if primary {
		w = sysMetric(0)
		h = sysMetric(1)
	} else {
		x, y, w, h = sysMetric(76), sysMetric(77), sysMetric(78), sysMetric(79)
	}
	if w <= 0 || h <= 0 {
		return nil, errors.New("no screen (is a user logged in?)")
	}
	screenDC, _, _ := procGetDC.Call(0)
	if screenDC == 0 {
		return nil, errors.New("GetDC failed")
	}
	defer procReleaseDC.Call(0, screenDC)
	memDC, _, _ := procCreateCompatibleDC.Call(screenDC)
	if memDC == 0 {
		return nil, errors.New("CreateCompatibleDC failed")
	}
	defer procDeleteDC.Call(memDC)
	bmp, _, _ := procCreateCompatibleBitmap.Call(screenDC, uintptr(w), uintptr(h))
	if bmp == 0 {
		return nil, errors.New("CreateCompatibleBitmap failed")
	}
	defer procDeleteObject.Call(bmp)
	old, _, _ := procSelectObject.Call(memDC, bmp)
	defer procSelectObject.Call(memDC, old)

	if r, _, _ := procBitBlt.Call(memDC, 0, 0, uintptr(w), uintptr(h), screenDC, uintptr(x), uintptr(y), 0x00CC0020|0x40000000); r == 0 {
		return nil, errors.New("BitBlt failed (secure desktop or locked?)")
	}
	drawCursor(memDC, x, y)

	bi := bitmapInfo{Header: bitmapInfoHeader{Width: w, Height: -h, Planes: 1, BitCount: 32}}
	bi.Header.Size = uint32(unsafe.Sizeof(bi.Header))
	n := int(w) * int(h) * 4
	if cap(screenBuf) < n {
		screenBuf = make([]byte, n)
	}
	buf := screenBuf[:n]
	if r, _, _ := procGetDIBits.Call(memDC, bmp, 0, uintptr(h), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&bi)), 0); r == 0 {
		return nil, errors.New("GetDIBits failed")
	}
	for i := 0; i < n; i += 4 { // BGRA → RGBA
		buf[i], buf[i+2], buf[i+3] = buf[i+2], buf[i], 255
	}
	src := &image.RGBA{Pix: buf, Stride: int(w) * 4, Rect: image.Rect(0, 0, int(w), int(h))}

	var out image.Image = src
	if int(w) > maxW {
		dw, dh := maxW, int(float64(h)*float64(maxW)/float64(w))
		dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
		draw.ApproxBiLinear.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Src, nil)
		out = dst
	}
	var jb bytes.Buffer
	if err := jpeg.Encode(&jb, out, &jpeg.Options{Quality: quality}); err != nil {
		return nil, err
	}
	return jb.Bytes(), nil
}

func sysMetric(i int) int32 {
	r, _, _ := procGetSystemMetrics.Call(uintptr(i))
	return int32(r)
}

func drawCursor(dc uintptr, originX, originY int32) {
	ci := cursorInfo{}
	ci.Size = uint32(unsafe.Sizeof(ci))
	if r, _, _ := procGetCursorInfo.Call(uintptr(unsafe.Pointer(&ci))); r == 0 || ci.Flags&1 == 0 || ci.Cursor == 0 {
		return
	}
	var ii iconInfo
	if r, _, _ := procGetIconInfo.Call(ci.Cursor, uintptr(unsafe.Pointer(&ii))); r != 0 {
		if ii.Mask != 0 {
			procDeleteObject.Call(ii.Mask)
		}
		if ii.Color != 0 {
			procDeleteObject.Call(ii.Color)
		}
	}
	cx := ci.X - originX - int32(ii.XHotspot)
	cy := ci.Y - originY - int32(ii.YHotspot)
	procDrawIconEx.Call(dc, uintptr(cx), uintptr(cy), ci.Cursor, 0, 0, 0, 0, 3) // DI_NORMAL
}
