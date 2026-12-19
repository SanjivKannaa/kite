//go:build windows

package main

import (
	"context"
	"time"

	"golang.org/x/sys/windows"
)

var (
	procLockWorkStation = user32.NewProc("LockWorkStation")
	procKeybdEvent      = user32.NewProc("keybd_event")
	procPostMessageW    = user32.NewProc("PostMessageW")
	powrprof            = windows.NewLazySystemDLL("powrprof.dll")
	procSetSuspendState = powrprof.NewProc("SetSuspendState")
)

func key(vk byte) func() error {
	return func() error {
		procKeybdEvent.Call(uintptr(vk), 0, 0, 0)
		procKeybdEvent.Call(uintptr(vk), 0, 2, 0) // KEYEVENTF_KEYUP
		return nil
	}
}

func run(name string, args ...string) func() error {
	return func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return command(ctx, name, args...).Run()
	}
}

func builtinActions() []Action {
	return []Action{
		{ID: "media-playpause", Label: "Play / pause", Group: "Media", builtin: key(0xB3)},
		{ID: "media-prev", Label: "Previous", Group: "Media", builtin: key(0xB1)},
		{ID: "media-next", Label: "Next", Group: "Media", builtin: key(0xB0)},
		{ID: "vol-down", Label: "Volume −", Group: "Media", builtin: key(0xAE)},
		{ID: "vol-up", Label: "Volume +", Group: "Media", builtin: key(0xAF)},
		{ID: "vol-mute", Label: "Mute", Group: "Media", builtin: key(0xAD)},
		{ID: "lock", Label: "Lock", Group: "Power", builtin: func() error { procLockWorkStation.Call(); return nil }},
		{ID: "monitor-off", Label: "Screen off", Group: "Power", builtin: func() error {
			procPostMessageW.Call(0xFFFF, 0x0112, 0xF170, 2) // HWND_BROADCAST, WM_SYSCOMMAND, SC_MONITORPOWER, off
			return nil
		}},
		{ID: "sleep", Label: "Sleep", Group: "Power", Confirm: true, builtin: func() error {
			go func() { time.Sleep(time.Second); procSetSuspendState.Call(0, 0, 0) }() // reply first
			return nil
		}},
		{ID: "restart", Label: "Restart (30 s)", Group: "Power", Confirm: true, builtin: run("shutdown", "/r", "/t", "30", "/c", "Restart requested from kite")},
		{ID: "shutdown", Label: "Shut down (30 s)", Group: "Power", Confirm: true, builtin: run("shutdown", "/s", "/t", "30", "/c", "Shutdown requested from kite")},
		{ID: "shutdown-now", Label: "Shut down now", Group: "Power", Confirm: true, builtin: run("shutdown", "/s", "/t", "0")},
		{ID: "shutdown-cancel", Label: "Cancel restart / shutdown", Group: "Power", builtin: run("shutdown", "/a")},
	}
}
