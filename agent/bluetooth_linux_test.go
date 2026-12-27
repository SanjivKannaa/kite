package main

import (
	"errors"
	"testing"

	"github.com/godbus/dbus/v5"
)

func TestBTKinds(t *testing.T) {
	for class, want := range map[uint32]string{0x240404: "headset", 0x240418: "headphones", 0x240414: "speaker", 0x002540: "keyboard", 0x002580: "mouse", 0x002508: "gamepad", 0x5a020c: "phone", 0: "other"} {
		if got := btKindFromClass(class); got != want {
			t.Errorf("class %#x: got %s, want %s", class, got, want)
		}
	}
	if k := btKindFromName("Xbox Wireless Controller"); k != "gamepad" {
		t.Error(k)
	}
}

func TestBluezDevice(t *testing.T) {
	v := func(x any) dbus.Variant { return dbus.MakeVariant(x) }
	d := map[string]dbus.Variant{"Address": v("AA:BB:CC:00:00:01"), "AddressType": v("public"), "Alias": v("Buds"), "Name": v("Buds"), "Icon": v("audio-headset"), "Class": v(uint32(0x240404)), "Paired": v(true), "Connected": v(true)}
	got, ok := bluezDevice(d, map[string]dbus.Variant{"Percentage": v(byte(70))}, false)
	if !ok || got.Battery == nil || *got.Battery != 70 || got.Kind != "headset" || !got.CanDisconnect || got.CanConnect || got.LE {
		t.Fatalf("%+v", got)
	}
	d["Paired"], d["Connected"] = v(false), v(false)
	if _, ok := bluezDevice(d, nil, false); ok {
		t.Error("a stranger's device is listed without scanning")
	}
	if got, ok := bluezDevice(d, nil, true); !ok || got.CanConnect {
		t.Errorf("while scanning: %+v %v", got, ok)
	}
	if s := btError(errors.New("br-connection-page-timeout")).Error(); s[:9] != "no answer" {
		t.Error(s)
	}
}
