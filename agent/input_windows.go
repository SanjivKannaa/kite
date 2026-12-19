//go:build windows

package main

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf16"
	"unsafe"
)

var (
	procSendInput    = user32.NewProc("SendInput")
	procSetCursorPos = user32.NewProc("SetCursorPos")
)

// INPUT on 64-bit Windows is 40 bytes: type (4) + padding (4) + a 32-byte union.
type mouseInput struct {
	typ       uint32
	_         uint32
	dx, dy    int32
	mouseData uint32
	flags     uint32
	time      uint32
	_         uint32
	extra     uintptr
}

type keyInput struct {
	typ   uint32
	_     uint32
	vk    uint16
	scan  uint16
	flags uint32
	time  uint32
	_     uint32
	extra uintptr
	_     [8]byte
}

const (
	mouseLeftDown, mouseLeftUp     = 0x0002, 0x0004
	mouseRightDown, mouseRightUp   = 0x0008, 0x0010
	mouseMiddleDown, mouseMiddleUp = 0x0020, 0x0040
	mouseWheel                     = 0x0800
	keyExtended, keyUp, keyUnicode = 0x0001, 0x0002, 0x0004
)

func sendMouse(flags uint32, data int32) error {
	in := mouseInput{typ: 0, flags: flags, mouseData: uint32(data)}
	if n, _, err := procSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in)); n != 1 {
		return fmt.Errorf("SendInput blocked (%v): an admin window or the lock screen is in front", err)
	}
	return nil
}

func sendKeys(ins []keyInput) error {
	if len(ins) == 0 {
		return nil
	}
	if n, _, err := procSendInput.Call(uintptr(len(ins)), uintptr(unsafe.Pointer(&ins[0])), unsafe.Sizeof(ins[0])); int(n) != len(ins) {
		return fmt.Errorf("SendInput blocked (%v): an admin window or the lock screen is in front", err)
	}
	return nil
}

// moveTo puts the pointer at (x, y) given as 0..1 of the captured area (process is DPI aware: physical pixels).
func moveTo(x, y float64, primary bool) {
	var ox, oy, w, h int32
	if primary {
		w, h = sysMetric(0), sysMetric(1)
	} else {
		ox, oy, w, h = sysMetric(76), sysMetric(77), sysMetric(78), sysMetric(79)
	}
	x = min(max(x, 0), 0.9999)
	y = min(max(y, 0), 0.9999)
	px := ox + int32(x*float64(w))
	py := oy + int32(y*float64(h))
	procSetCursorPos.Call(uintptr(px), uintptr(py))
}

func buttonFlags(b string) (down, up uint32) {
	switch b {
	case "right":
		return mouseRightDown, mouseRightUp
	case "middle":
		return mouseMiddleDown, mouseMiddleUp
	}
	return mouseLeftDown, mouseLeftUp
}

var vkNames = map[string]uint16{
	"enter": 0x0D, "return": 0x0D, "backspace": 0x08, "tab": 0x09, "esc": 0x1B, "escape": 0x1B, "space": 0x20,
	"pageup": 0x21, "pagedown": 0x22, "end": 0x23, "home": 0x24, "left": 0x25, "up": 0x26, "right": 0x27, "down": 0x28,
	"insert": 0x2D, "delete": 0x2E, "del": 0x2E, "win": 0x5B, "ctrl": 0x11, "control": 0x11, "alt": 0x12, "shift": 0x10,
	"capslock": 0x14, "printscreen": 0x2C, "menu": 0x5D,
	"volup": 0xAF, "voldown": 0xAE, "mute": 0xAD, "playpause": 0xB3,
}

// extended keys need KEYEVENTF_EXTENDEDKEY
var vkExtended = map[uint16]bool{0x21: true, 0x22: true, 0x23: true, 0x24: true, 0x25: true, 0x26: true, 0x27: true, 0x28: true, 0x2D: true, 0x2E: true, 0x5B: true, 0x5D: true}

func vkFor(name string) (uint16, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if v, ok := vkNames[name]; ok {
		return v, nil
	}
	if len(name) == 1 {
		c := name[0]
		if c >= 'a' && c <= 'z' {
			return uint16(c - 'a' + 'A'), nil
		}
		if c >= '0' && c <= '9' {
			return uint16(c), nil
		}
	}
	if len(name) >= 2 && name[0] == 'f' {
		var n int
		if _, err := fmt.Sscanf(name[1:], "%d", &n); err == nil && n >= 1 && n <= 24 {
			return uint16(0x70 + n - 1), nil
		}
	}
	return 0, fmt.Errorf("unknown key %q", name)
}

// pressCombo presses e.g. "ctrl+shift+esc": all keys down in order, then up in reverse.
func pressCombo(combo string) error {
	parts := strings.Split(combo, "+")
	vks := make([]uint16, 0, len(parts))
	for _, p := range parts {
		vk, err := vkFor(p)
		if err != nil {
			return err
		}
		vks = append(vks, vk)
	}
	var ins []keyInput
	for _, vk := range vks {
		ins = append(ins, keyInput{typ: 1, vk: vk, flags: extFlag(vk)})
	}
	for i := len(vks) - 1; i >= 0; i-- {
		ins = append(ins, keyInput{typ: 1, vk: vks[i], flags: extFlag(vks[i]) | keyUp})
	}
	return sendKeys(ins)
}

func extFlag(vk uint16) uint32 {
	if vkExtended[vk] {
		return keyExtended
	}
	return 0
}

// typeText sends Unicode characters, so any language/emoji works regardless of the keyboard layout.
func typeText(s string) error {
	var ins []keyInput
	for _, u := range utf16.Encode([]rune(s)) {
		if u == '\n' {
			ins = append(ins, keyInput{typ: 1, vk: 0x0D}, keyInput{typ: 1, vk: 0x0D, flags: keyUp})
			continue
		}
		ins = append(ins, keyInput{typ: 1, scan: u, flags: keyUnicode}, keyInput{typ: 1, scan: u, flags: keyUnicode | keyUp})
	}
	return sendKeys(ins)
}

func sendInput(e InputEvent, primary bool) error {
	switch e.T {
	case "move":
		moveTo(e.X, e.Y, primary)
	case "down", "up", "click":
		moveTo(e.X, e.Y, primary)
		d, u := buttonFlags(e.B)
		if e.T != "up" {
			if err := sendMouse(d, 0); err != nil {
				return err
			}
		}
		if e.T == "click" {
			time.Sleep(15 * time.Millisecond)
		}
		if e.T != "down" {
			return sendMouse(u, 0)
		}
	case "scroll":
		if e.X > 0 || e.Y > 0 {
			moveTo(e.X, e.Y, primary)
		}
		n := max(min(e.N, 50), -50)
		return sendMouse(mouseWheel, int32(n*120))
	case "text":
		return typeText(e.S)
	case "key":
		return pressCombo(e.K)
	default:
		return fmt.Errorf("unknown event %q", e.T)
	}
	return nil
}
