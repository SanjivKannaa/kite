package main

// BlueZ (bluetoothd) over the system D-Bus. Nothing is made discoverable; pairing happens only when asked for.

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	bluez     = "org.bluez"
	btAgent   = dbus.ObjectPath("/kite/agent")
	btScanFor = 25 * time.Second
)

type bluezBT struct {
	mu       sync.Mutex
	conn     *dbus.Conn
	scanTill time.Time
}

func newBTBackend() btBackend { return &bluezBT{} }

type btObjects map[dbus.ObjectPath]map[string]map[string]dbus.Variant

func (b *bluezBT) bus() (*dbus.Conn, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conn != nil && b.conn.Connected() {
		return b.conn, nil
	}
	c, err := dbus.ConnectSystemBus()
	if err != nil {
		return nil, err
	}
	c.Export(pairAgent{}, btAgent, "org.bluez.Agent1")
	b.conn = c
	return c, nil
}

func (b *bluezBT) objects(ctx context.Context) (*dbus.Conn, btObjects, error) {
	c, err := b.bus()
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var objs btObjects
	err = c.Object(bluez, "/").CallWithContext(ctx, "org.freedesktop.DBus.ObjectManager.GetManagedObjects", 0).Store(&objs)
	if err != nil {
		var de dbus.Error
		if errors.As(err, &de) && (strings.Contains(de.Name, "ServiceUnknown") || strings.Contains(de.Name, "NameHasNoOwner")) {
			return nil, nil, errors.New("the Bluetooth service (bluez) is not running on this machine")
		}
		return nil, nil, err
	}
	return c, objs, nil
}

func adapterOf(objs btObjects) (dbus.ObjectPath, map[string]dbus.Variant) {
	var best dbus.ObjectPath
	for p, o := range objs {
		if _, ok := o["org.bluez.Adapter1"]; ok && (best == "" || p < best) {
			best = p
		}
	}
	return best, objs[best]["org.bluez.Adapter1"]
}

func prop[T any](m map[string]dbus.Variant, k string) (v T) {
	if x, ok := m[k]; ok {
		v, _ = x.Value().(T)
	}
	return v
}

func (b *bluezBT) state(ctx context.Context) BTState {
	_, objs, err := b.objects(ctx)
	if err != nil {
		return BTState{Error: err.Error()}
	}
	ap, a := adapterOf(objs)
	if ap == "" {
		return BTState{Error: "no Bluetooth adapter found"}
	}
	st := BTState{Available: true, On: prop[bool](a, "Powered"), CanPair: true, Scanning: prop[bool](a, "Discovering"),
		Adapter: prop[string](a, "Alias"), Address: prop[string](a, "Address")}
	for p, o := range objs {
		if d, ok := o["org.bluez.Device1"]; ok && strings.HasPrefix(string(p), string(ap)+"/") {
			if dev, ok := bluezDevice(d, o["org.bluez.Battery1"], st.Scanning); ok {
				st.Devices = append(st.Devices, dev)
			}
		}
	}
	return st
}

func bluezDevice(d, bat map[string]dbus.Variant, scanning bool) (BTDevice, bool) {
	paired := prop[bool](d, "Paired")
	name := prop[string](d, "Name")
	if !paired && (!scanning || name == "") { // strangers only while looking for a device to pair, and only if they have a name
		return BTDevice{}, false
	}
	conn := prop[bool](d, "Connected")
	v := BTDevice{ID: prop[string](d, "Address"), Name: prop[string](d, "Alias"), Paired: paired, Connected: conn,
		LE: prop[string](d, "AddressType") == "random" || prop[uint32](d, "Class") == 0, CanConnect: paired && !conn, CanDisconnect: conn}
	v.Kind = bluezKind(prop[string](d, "Icon"), prop[uint32](d, "Class"), v.Name)
	if _, ok := bat["Percentage"]; ok {
		n := int(prop[byte](bat, "Percentage"))
		v.Battery = &n
	}
	if _, ok := d["RSSI"]; ok {
		n := int(prop[int16](d, "RSSI"))
		v.RSSI = &n
	}
	return v, true
}

func bluezKind(icon string, class uint32, name string) string {
	switch icon {
	case "audio-headset":
		return "headset"
	case "audio-headphones":
		return "headphones"
	case "audio-card", "audio-speakers":
		return "speaker"
	case "input-mouse":
		return "mouse"
	case "input-keyboard":
		return "keyboard"
	case "input-gaming":
		return "gamepad"
	case "input-tablet":
		return "pen"
	case "phone":
		return "phone"
	case "computer":
		return "computer"
	}
	if class != 0 {
		if k := btKindFromClass(class); k != "other" {
			return k
		}
	}
	return btKindFromName(name)
}

func (b *bluezBT) power(ctx context.Context, c *dbus.Conn, ap dbus.ObjectPath, a map[string]dbus.Variant) error {
	if prop[bool](a, "Powered") {
		return nil
	}
	return c.Object(bluez, ap).CallWithContext(ctx, "org.freedesktop.DBus.Properties.Set", 0, "org.bluez.Adapter1", "Powered", dbus.MakeVariant(true)).Err
}

func (b *bluezBT) do(ctx context.Context, id, verb string) error {
	c, objs, err := b.objects(ctx)
	if err != nil {
		return err
	}
	ap, a := adapterOf(objs)
	if ap == "" {
		return errors.New("no Bluetooth adapter found")
	}
	path := ap + dbus.ObjectPath("/dev_"+strings.ReplaceAll(id, ":", "_"))
	d, ok := objs[path]["org.bluez.Device1"]
	if !ok {
		return errors.New("that device is not known here any more; scan again")
	}
	if err := b.power(ctx, c, ap, a); err != nil {
		return btError(err)
	}
	dev := c.Object(bluez, path)
	switch verb {
	case "disconnect":
		return btError(dev.CallWithContext(ctx, "org.bluez.Device1.Disconnect", 0).Err)
	case "forget":
		return btError(c.Object(bluez, ap).CallWithContext(ctx, "org.bluez.Adapter1.RemoveDevice", 0, path).Err)
	case "pair":
		if !prop[bool](d, "Paired") {
			mgr := c.Object(bluez, "/org/bluez")
			if err := mgr.CallWithContext(ctx, "org.bluez.AgentManager1.RegisterAgent", 0, btAgent, "NoInputNoOutput").Err; err != nil && !strings.Contains(err.Error(), "Exists") {
				return btError(err)
			}
			err := dev.CallWithContext(ctx, "org.bluez.Device1.Pair", 0).Err
			mgr.Call("org.bluez.AgentManager1.UnregisterAgent", 0, btAgent) // only accept pairing while asked to
			if err != nil {
				if ctx.Err() != nil {
					dev.Call("org.bluez.Device1.CancelPairing", 0)
				}
				return btError(err)
			}
		}
		dev.CallWithContext(ctx, "org.freedesktop.DBus.Properties.Set", 0, "org.bluez.Device1", "Trusted", dbus.MakeVariant(true)) // may reconnect by itself
	case "connect":
		if !prop[bool](d, "Paired") {
			return errors.New("pair it first")
		}
	}
	return btError(dev.CallWithContext(ctx, "org.bluez.Device1.Connect", 0).Err)
}

// scan looks for new devices for btScanFor; BlueZ ties the scan to this D-Bus connection.
func (b *bluezBT) scan(ctx context.Context) error {
	c, objs, err := b.objects(ctx)
	if err != nil {
		return err
	}
	ap, a := adapterOf(objs)
	if ap == "" {
		return errors.New("no Bluetooth adapter found")
	}
	if err := b.power(ctx, c, ap, a); err != nil {
		return btError(err)
	}
	b.mu.Lock()
	running := time.Now().Before(b.scanTill)
	b.scanTill = time.Now().Add(btScanFor)
	b.mu.Unlock()
	if running {
		return nil
	}
	if err := c.Object(bluez, ap).CallWithContext(ctx, "org.bluez.Adapter1.StartDiscovery", 0).Err; err != nil {
		b.mu.Lock()
		b.scanTill = time.Time{}
		b.mu.Unlock()
		return btError(err)
	}
	go func() {
		for {
			b.mu.Lock()
			left := time.Until(b.scanTill)
			b.mu.Unlock()
			if left <= 0 {
				break
			}
			time.Sleep(left)
		}
		c.Object(bluez, ap).Call("org.bluez.Adapter1.StopDiscovery", 0)
	}()
	return nil
}

// btError turns BlueZ errors into something readable.
func btError(err error) error {
	if err == nil {
		return nil
	}
	s := err.Error()
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return errors.New("no answer: is the device on and close by?")
	case strings.Contains(s, "page-timeout"), strings.Contains(s, "Host is down"), strings.Contains(s, "le-connection-abort"), strings.Contains(s, "connection-abort"):
		return errors.New("no answer: is the device on, close by and not connected to something else?")
	case strings.Contains(s, "profile-unavailable"), strings.Contains(s, "Protocol not available"):
		return errors.New("this machine has no use for that device (for example, no audio system for headphones)")
	case strings.Contains(s, "uthentication"):
		return errors.New("pairing was refused; put the device in pairing mode and try again (devices that need a code can't be paired from kite)")
	case strings.Contains(s, "In Progress"), strings.Contains(s, "in progress"):
		return errors.New("already connecting, wait a moment")
	}
	return errors.New(strings.TrimPrefix(s, "org.bluez.Error."))
}

// pairAgent answers BlueZ's questions while kite pairs a device the user picked. It can't show or type codes.
type pairAgent struct{}

var errRejected = dbus.NewError("org.bluez.Error.Rejected", []any{"kite can't enter codes"})

func (pairAgent) Release() *dbus.Error                                       { return nil }
func (pairAgent) Cancel() *dbus.Error                                        { return nil }
func (pairAgent) RequestAuthorization(dbus.ObjectPath) *dbus.Error           { return nil }
func (pairAgent) RequestConfirmation(dbus.ObjectPath, uint32) *dbus.Error    { return nil }
func (pairAgent) AuthorizeService(dbus.ObjectPath, string) *dbus.Error       { return nil }
func (pairAgent) DisplayPinCode(dbus.ObjectPath, string) *dbus.Error         { return errRejected }
func (pairAgent) DisplayPasskey(dbus.ObjectPath, uint32, uint16) *dbus.Error { return errRejected }
func (pairAgent) RequestPinCode(dbus.ObjectPath) (string, *dbus.Error)       { return "0000", nil }
func (pairAgent) RequestPasskey(dbus.ObjectPath) (uint32, *dbus.Error)       { return 0, errRejected }
