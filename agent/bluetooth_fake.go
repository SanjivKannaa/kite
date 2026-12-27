//go:build fakebt

package main

// go build -tags fakebt: made-up devices, to try the dashboard, the phone app and the desktop widget without hardware.

import (
	"context"
	"errors"
	"time"
)

type fake struct{ devs []BTDevice }

func pct(n int) *int { return &n }

func init() {
	fakeBT = &fake{[]BTDevice{
		{ID: "AA:BB:CC:00:00:01", Name: "WH-1000XM5", Kind: "headphones", Paired: true, Connected: true, Battery: pct(82), CanDisconnect: true},
		{ID: "AA:BB:CC:00:00:02", Name: "Xbox Wireless Controller", Kind: "gamepad", LE: true, Paired: true, Connected: true, Battery: pct(35), Hint: "Windows has no way to disconnect this kind of device. Turn it off instead."},
		{ID: "AA:BB:CC:00:00:03", Name: "MX Master 3S with a rather long name", Kind: "mouse", LE: true, Paired: true, Connected: true, Battery: pct(9)},
		{ID: "AA:BB:CC:00:00:04", Name: "Old Keyboard", Kind: "keyboard", Paired: true, Connected: true, CanDisconnect: true},
		{ID: "AA:BB:CC:00:00:05", Name: "OnePlus Buds", Kind: "headset", Paired: true, Battery: pct(60), CanConnect: true},
	}}
}

func (f *fake) state(context.Context) BTState {
	return BTState{Available: true, On: true, Adapter: "fake", CanPair: true, Devices: append([]BTDevice(nil), f.devs...)}
}

func (f *fake) do(_ context.Context, id, verb string) error {
	time.Sleep(time.Second)
	for i := range f.devs {
		d := &f.devs[i]
		if d.ID != id {
			continue
		}
		if d.Name == "Old Keyboard" {
			return errors.New("no answer: is the device on and close by?")
		}
		d.Connected = verb == "connect"
		d.CanConnect, d.CanDisconnect = !d.Connected, d.Connected
		return nil
	}
	return errors.New("no such device")
}

func (f *fake) scan(context.Context) error { return nil }
