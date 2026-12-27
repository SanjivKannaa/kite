package main

// Windows Bluetooth without WinRT:
//   - devices, names, battery, "is connected": the Plug and Play tree (cfgmgr32). Battery is the value Settings shows.
//   - class and connection of classic devices: bluetoothapis.dll
//   - connect / disconnect audio: the Bluetooth audio driver's "one-shot reconnect" property (Settings uses the same)
//   - disconnect other classic devices: IOCTL_BTH_DISCONNECT_DEVICE
// Mice, keyboards, controllers and Low Energy devices connect by themselves; Windows has no call to do it for them.

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	btapis                   = windows.NewLazySystemDLL("bluetoothapis.dll")
	procBTFindFirstRadio     = btapis.NewProc("BluetoothFindFirstRadio")
	procBTFindRadioClose     = btapis.NewProc("BluetoothFindRadioClose")
	procBTGetRadioInfo       = btapis.NewProc("BluetoothGetRadioInfo")
	procBTFindFirstDevice    = btapis.NewProc("BluetoothFindFirstDevice")
	procBTFindNextDevice     = btapis.NewProc("BluetoothFindNextDevice")
	procBTFindDeviceClose    = btapis.NewProc("BluetoothFindDeviceClose")
	cfgmgr32                 = windows.NewLazySystemDLL("cfgmgr32.dll")
	procCMGetDeviceIDListLen = cfgmgr32.NewProc("CM_Get_Device_ID_List_SizeW")
	procCMGetDeviceIDList    = cfgmgr32.NewProc("CM_Get_Device_ID_ListW")
	procCMLocateDevNode      = cfgmgr32.NewProc("CM_Locate_DevNodeW")
	procCMGetDevNodeProperty = cfgmgr32.NewProc("CM_Get_DevNode_PropertyW")
	procCMGetParent          = cfgmgr32.NewProc("CM_Get_Parent")
	procCMGetChild           = cfgmgr32.NewProc("CM_Get_Child")
	procCMGetSibling         = cfgmgr32.NewProc("CM_Get_Sibling")
	procCMGetDeviceID        = cfgmgr32.NewProc("CM_Get_Device_IDW")
	ole32                    = windows.NewLazySystemDLL("ole32.dll")
	procCoCreateInstance     = ole32.NewProc("CoCreateInstance")
)

type btSearchParams struct {
	Size                                                   uint32
	Authenticated, Remembered, Unknown, Connected, Inquiry int32
	Timeout                                                byte
	Radio                                                  windows.Handle
}

type btDeviceInfo struct {
	Size                                 uint32
	Address                              uint64
	Class                                uint32
	Connected, Remembered, Authenticated int32
	LastSeen, LastUsed                   windows.Systemtime
	Name                                 [248]uint16
}

type btRadioInfo struct {
	Size         uint32
	Address      uint64
	Name         [248]uint16
	Class        uint32
	Subversion   uint16
	Manufacturer uint16
}

const ioctlBTHDisconnect = 0x41000c

type devPropKey struct {
	fmtid windows.GUID
	pid   uint32
}

func mustGUID(s string) windows.GUID {
	g, err := windows.GUIDFromString(s)
	if err != nil {
		panic(err)
	}
	return g
}

var (
	pkFriendlyName = devPropKey{mustGUID("{a45c254e-df1c-4efd-8020-67d146a850e0}"), 14}
	pkClass        = devPropKey{mustGUID("{a45c254e-df1c-4efd-8020-67d146a850e0}"), 9}
	pkBattery      = devPropKey{mustGUID("{104ea319-6ee2-4701-bd47-8ddbf425bbe5}"), 2}  // byte, %
	pkConnected    = devPropKey{mustGUID("{83da6326-97a6-4088-9453-a1923f573b29}"), 15} // bool

	// address inside an instance id: DEV_AABBCCDDEEFF, …&AABBCCDDEEFF_C00000000, …_AABBCCDDEEFF\…
	reBTAddr = regexp.MustCompile(`(?:DEV_|&|_)([0-9A-F]{12})(?:_|\\|$)`)
)

type windowsBT struct{}

func newBTBackend() btBackend { return windowsBT{} }

func macString(a uint64) string {
	return fmt.Sprintf("%02X:%02X:%02X:%02X:%02X:%02X", byte(a>>40), byte(a>>32), byte(a>>24), byte(a>>16), byte(a>>8), byte(a))
}

// addrIn finds the device address in a PnP instance id ("" if none).
func addrIn(id string) string {
	m := reBTAddr.FindStringSubmatch(strings.ToUpper(id))
	if m == nil || m[1] == "000000000000" {
		return ""
	}
	var a uint64
	fmt.Sscanf(m[1], "%x", &a)
	return macString(a)
}

// ---- Plug and Play tree ----

func pnpIDs(enumerator string) []string {
	const filterEnumerator, filterPresent = 0x1, 0x100
	f, _ := windows.UTF16PtrFromString(enumerator)
	var n uint32
	if r, _, _ := procCMGetDeviceIDListLen.Call(uintptr(unsafe.Pointer(&n)), uintptr(unsafe.Pointer(f)), filterEnumerator|filterPresent); r != 0 || n < 2 {
		return nil
	}
	buf := make([]uint16, n)
	if r, _, _ := procCMGetDeviceIDList.Call(uintptr(unsafe.Pointer(f)), uintptr(unsafe.Pointer(&buf[0])), uintptr(n), filterEnumerator|filterPresent); r != 0 {
		return nil
	}
	var out []string
	for len(buf) > 0 && buf[0] != 0 {
		s := windows.UTF16ToString(buf)
		out = append(out, s)
		buf = buf[len(windows.StringToUTF16(s)):]
	}
	return out
}

func devNode(id string) (uint32, bool) {
	p, _ := windows.UTF16PtrFromString(id)
	var inst uint32
	r, _, _ := procCMLocateDevNode.Call(uintptr(unsafe.Pointer(&inst)), uintptr(unsafe.Pointer(p)), 0)
	return inst, r == 0
}

func devProp(inst uint32, k devPropKey) []byte {
	var typ uint32
	buf := make([]byte, 1024)
	n := uint32(len(buf))
	r, _, _ := procCMGetDevNodeProperty.Call(uintptr(inst), uintptr(unsafe.Pointer(&k)), uintptr(unsafe.Pointer(&typ)), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n)), 0)
	if r != 0 || int(n) > len(buf) {
		return nil
	}
	return buf[:n]
}

func devPropString(inst uint32, k devPropKey) string {
	b := devProp(inst, k)
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = uint16(b[2*i]) | uint16(b[2*i+1])<<8
	}
	return windows.UTF16ToString(u)
}

func devID(inst uint32) string {
	buf := make([]uint16, 512)
	if r, _, _ := procCMGetDeviceID.Call(uintptr(inst), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0); r != 0 {
		return ""
	}
	return windows.UTF16ToString(buf)
}

// inputKind walks the nodes under a device looking for the keyboard / mouse / controller Windows made out of it.
func inputKind(inst uint32, depth int) string {
	var c uint32
	if depth > 4 {
		return ""
	}
	r, _, _ := procCMGetChild.Call(uintptr(unsafe.Pointer(&c)), uintptr(inst), 0)
	kind := ""
	for r == 0 {
		switch strings.ToLower(devPropString(c, pkClass)) {
		case "xnacomposite", "xboxcomposite":
			return "gamepad"
		case "keyboard":
			kind = "keyboard" // a keyboard often has a mouse node too (media keys, touchpad), not the other way round
		case "mouse":
			if kind == "" {
				kind = "mouse"
			}
		}
		if k := inputKind(c, depth+1); k != "" && (kind == "" || k == "keyboard" || k == "gamepad") {
			kind = k
		}
		var next uint32
		r, _, _ = procCMGetSibling.Call(uintptr(unsafe.Pointer(&next)), uintptr(c), 0)
		c = next
	}
	return kind
}

// ---- classic devices ----

func btRadio() (windows.Handle, bool) {
	if procBTFindFirstRadio.Find() != nil {
		return 0, false
	}
	size := uint32(4) // BLUETOOTH_FIND_RADIO_PARAMS
	var h windows.Handle
	f, _, _ := procBTFindFirstRadio.Call(uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&h)))
	if f == 0 {
		return 0, false
	}
	procBTFindRadioClose.Call(f)
	return h, true
}

func classicDevices(radio windows.Handle) []btDeviceInfo {
	sp := btSearchParams{Authenticated: 1, Remembered: 1, Connected: 1, Radio: radio}
	sp.Size = uint32(unsafe.Sizeof(sp))
	var di btDeviceInfo
	di.Size = uint32(unsafe.Sizeof(di))
	f, _, _ := procBTFindFirstDevice.Call(uintptr(unsafe.Pointer(&sp)), uintptr(unsafe.Pointer(&di)))
	if f == 0 {
		return nil
	}
	defer procBTFindDeviceClose.Call(f)
	var out []btDeviceInfo
	for {
		out = append(out, di)
		di = btDeviceInfo{Size: uint32(unsafe.Sizeof(di))}
		if r, _, _ := procBTFindNextDevice.Call(f, uintptr(unsafe.Pointer(&di))); r == 0 {
			return out
		}
	}
}

func sysTimeMS(t windows.Systemtime) int64 {
	if t.Year < 2000 {
		return 0
	}
	return time.Date(int(t.Year), time.Month(t.Month), int(t.Day), int(t.Hour), int(t.Minute), int(t.Second), 0, time.UTC).UnixMilli()
}

// ---- state ----

func (windowsBT) state(context.Context) BTState {
	st := BTState{}
	if radio, ok := btRadio(); ok {
		st.Available, st.On = true, true
		ri := btRadioInfo{}
		ri.Size = uint32(unsafe.Sizeof(ri))
		if r, _, _ := procBTGetRadioInfo.Call(uintptr(radio), uintptr(unsafe.Pointer(&ri))); r == 0 {
			st.Adapter, st.Address = windows.UTF16ToString(ri.Name[:]), macString(ri.Address)
		}
		defer windows.CloseHandle(radio)
		devs := map[string]*BTDevice{}
		var order []string
		get := func(id string) *BTDevice {
			d := devs[id]
			if d == nil {
				d = &BTDevice{ID: id, Paired: true}
				devs[id] = d
				order = append(order, id)
			}
			return d
		}
		for _, di := range classicDevices(radio) {
			if di.Authenticated == 0 && di.Remembered == 0 {
				continue
			}
			d := get(macString(di.Address))
			d.Name, d.Kind, d.Connected = windows.UTF16ToString(di.Name[:]), btKindFromClass(di.Class), di.Connected != 0
			d.LastSeen = max(sysTimeMS(di.LastSeen), sysTimeMS(di.LastUsed))
		}
		audio := map[string]bool{}
		for _, id := range pnpIDs("BTHLE") {
			a := addrIn(id)
			inst, ok := devNode(id)
			if a == "" || !ok || !strings.HasPrefix(strings.ToUpper(id), `BTHLE\DEV_`) {
				continue
			}
			_, dual := devs[a]
			d := get(a)
			if !dual {
				d.LE, d.Name, d.Kind = true, devPropString(inst, pkFriendlyName), "other"
			}
			if b := devProp(inst, pkConnected); len(b) == 1 && b[0] != 0 {
				d.Connected = true
			}
			btBattery(d, inst)
			if d.Kind == "other" {
				if k := inputKind(inst, 0); k != "" {
					d.Kind = k
				}
			}
		}
		for _, id := range pnpIDs("BTHENUM") {
			a := addrIn(id)
			d := devs[a]
			inst, ok := devNode(id)
			if d == nil || !ok {
				continue
			}
			up := strings.ToUpper(id)
			if strings.Contains(up, "{0000110B-") || strings.Contains(up, "{0000111E-") || strings.Contains(up, "{00001108-") { // A2DP sink, hands-free, headset
				audio[a] = true
			}
			btBattery(d, inst) // usually on the hands-free node
		}
		for _, id := range order {
			d := devs[id]
			if d.Name == "" {
				d.Name = id
			}
			if d.Kind == "other" || d.Kind == "" {
				d.Kind = btKindFromName(d.Name)
			}
			d.CanConnect = audio[id] && !d.Connected
			d.CanDisconnect = d.Connected && !d.LE
			switch {
			case !d.Connected && !d.CanConnect:
				d.Hint = "Turn it on or press a button: it connects by itself."
			case d.Connected && !d.CanDisconnect:
				d.Hint = "Windows has no way to disconnect this kind of device. Turn it off instead."
			}
			st.Devices = append(st.Devices, *d)
		}
		st.Devices = mergeTwins(st.Devices)
		return st
	}
	st.Error = "Bluetooth is off, or this PC has no Bluetooth adapter"
	return st
}

// mergeTwins folds "LE_WH-1000XM4" into "WH-1000XM4": some headphones pair twice, and only one half has the battery.
func mergeTwins(in []BTDevice) []BTDevice {
	byName := map[string]int{}
	for i, d := range in {
		if !d.LE {
			byName[d.Name] = i
		}
	}
	var out []BTDevice
	drop := map[int]bool{}
	for i, d := range in {
		if j, ok := byName[strings.TrimPrefix(d.Name, "LE_")]; ok && d.LE {
			if in[j].Battery == nil {
				in[j].Battery = d.Battery
			}
			drop[i] = true
		}
	}
	for i, d := range in {
		if !drop[i] {
			out = append(out, d)
		}
	}
	return out
}

func btBattery(d *BTDevice, inst uint32) {
	if b := devProp(inst, pkBattery); len(b) == 1 && b[0] <= 100 {
		n := int(b[0])
		d.Battery = &n
	}
}

func (windowsBT) scan(context.Context) error {
	return errors.New("pair new devices in Windows Settings → Bluetooth")
}

func (w windowsBT) find(ctx context.Context, id string) *BTDevice {
	for _, d := range w.state(ctx).Devices {
		if d.ID == id {
			return &d
		}
	}
	return nil
}

func (w windowsBT) do(ctx context.Context, id, verb string) error {
	d := w.find(ctx, id)
	if d == nil {
		return errors.New("that device is not paired with this PC (or Bluetooth is off)")
	}
	want := verb == "connect"
	switch {
	case verb != "connect" && verb != "disconnect":
		return w.scan(ctx)
	case d.Connected == want:
		return nil
	case want && !d.CanConnect, !want && !d.CanDisconnect:
		return errors.New(d.Hint)
	}
	n, err := btAudioOneShot(id, want)
	if n == 0 && !want {
		err = btDropLink(id)
	}
	if err != nil {
		return err
	}
	start, dropped := time.Now(), n == 0
	for ctx.Err() == nil { // the driver answers at once; the link takes a few seconds
		if !want && !dropped && time.Since(start) > 4*time.Second { // audio is gone but something else holds the link
			dropped = true
			btDropLink(id)
		}
		if d = w.find(ctx, id); d != nil && d.Connected == want {
			time.Sleep(700 * time.Millisecond) // battery shows up a moment later
			return nil
		}
		select {
		case <-ctx.Done():
		case <-time.After(500 * time.Millisecond):
		}
	}
	if want {
		return errors.New("no answer: is the device on, close by and not connected to something else?")
	}
	return errors.New("it is still connected")
}

func btDropLink(id string) error {
	radio, ok := btRadio()
	if !ok {
		return errors.New("Bluetooth is off")
	}
	defer windows.CloseHandle(radio)
	var a uint64
	fmt.Sscanf(strings.ReplaceAll(id, ":", ""), "%x", &a)
	var n uint32
	return windows.DeviceIoControl(radio, ioctlBTHDisconnect, (*byte)(unsafe.Pointer(&a)), 8, nil, 0, &n, nil)
}

// ---- audio: find the Bluetooth audio endpoints of a device and poke the driver ----

// comObj is any COM object: a pointer to its method table.
type comObj struct{ vt *[32]uintptr }

func (o *comObj) call(i int, args ...uintptr) error {
	r, _, _ := syscall.SyscallN(o.vt[i], append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)...)
	runtime.KeepAlive(o)
	if int32(r) < 0 {
		return syscall.Errno(uint32(r))
	}
	return nil
}

func (o *comObj) release() {
	if o != nil {
		o.call(2)
	}
}

var (
	clsidMMDeviceEnumerator = mustGUID("{bcde0395-e52f-467c-8e3d-c4579291692e}")
	iidMMDeviceEnumerator   = mustGUID("{a95664d2-9614-4f35-a746-de8db63617e6}")
	iidDeviceTopology       = mustGUID("{2a07407e-6497-4a18-9787-32f79bd0d98f}")
	iidKsControl            = mustGUID("{28f54685-06fd-11d2-b27a-00a0c9223196}")
	ksPropsetBtAudio        = mustGUID("{7fa06c40-b8f6-4c7e-8556-e8c33a12e54d}")
)

type ksProperty struct {
	set       windows.GUID
	id, flags uint32
}

const clsctxAll = 23

// btAudioOneShot asks every audio endpoint of the device to connect or disconnect; n = endpoints that took it.
func btAudioOneShot(addr string, connect bool) (n int, err error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if e := windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED); e == nil || e == syscall.Errno(1) { // 1 = S_FALSE, already initialised
		defer windows.CoUninitialize()
	}
	var en, coll *comObj
	if r, _, _ := procCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsidMMDeviceEnumerator)), 0, clsctxAll, uintptr(unsafe.Pointer(&iidMMDeviceEnumerator)), uintptr(unsafe.Pointer(&en))); int32(r) < 0 || en == nil {
		return 0, fmt.Errorf("Windows audio is not available (%#x)", uint32(r))
	}
	defer en.release()
	const eAll, anyState = 2, 0xf
	if err := en.call(3, eAll, anyState, uintptr(unsafe.Pointer(&coll))); err != nil {
		return 0, err
	}
	defer coll.release()
	var count uint32
	coll.call(3, uintptr(unsafe.Pointer(&count)))
	done := map[string]bool{}
	for i := uint32(0); i < count; i++ {
		var ep *comObj
		if coll.call(4, uintptr(i), uintptr(unsafe.Pointer(&ep))) != nil || ep == nil {
			continue
		}
		id := endpointDevice(ep)
		ep.release()
		if id == "" || done[id] || ksDeviceAddr(id) != addr {
			continue
		}
		done[id] = true
		if e := ksOneShot(en, id, connect); e != nil {
			err = e
		} else {
			n++
		}
	}
	if n > 0 {
		return n, nil
	}
	if err == nil && connect {
		err = errors.New("Windows has no audio driver entry for this device; remove it and pair it again")
	}
	return 0, err
}

// endpointDevice returns the id of the driver filter behind a speaker/microphone endpoint.
func endpointDevice(ep *comObj) string {
	var topo, conn *comObj
	if ep.call(3, uintptr(unsafe.Pointer(&iidDeviceTopology)), clsctxAll, 0, uintptr(unsafe.Pointer(&topo))) != nil || topo == nil {
		return ""
	}
	defer topo.release()
	if topo.call(4, 0, uintptr(unsafe.Pointer(&conn))) != nil || conn == nil {
		return ""
	}
	defer conn.release()
	var p *uint16
	if conn.call(10, uintptr(unsafe.Pointer(&p))) != nil || p == nil { // GetDeviceIdConnectedTo
		return ""
	}
	defer windows.CoTaskMemFree(unsafe.Pointer(p))
	return windows.UTF16PtrToString(p)
}

// ksDeviceAddr: {2}.\\?\bthenum#{0000110b-…}#7&…&AABBCCDDEEFF_C00000000#{…}\… has the address itself; for the
// hands-free endpoint (bthhfenum#bthhfpaudio#…) it is on a parent node.
func ksDeviceAddr(id string) string {
	i := strings.Index(id, `\\?\`)
	if i < 0 {
		return ""
	}
	p := id[i+4:]
	if !strings.HasPrefix(strings.ToLower(p), "bth") {
		return ""
	}
	if j := strings.LastIndex(p, "#{"); j > 0 {
		p = p[:j]
	}
	p = strings.ReplaceAll(p, "#", `\`)
	if a := addrIn(p); a != "" {
		return a
	}
	inst, ok := devNode(p)
	for k := 0; ok && k < 4; k++ {
		var up uint32
		if r, _, _ := procCMGetParent.Call(uintptr(unsafe.Pointer(&up)), uintptr(inst), 0); r != 0 {
			return ""
		}
		inst = up
		if a := addrIn(devID(inst)); a != "" {
			return a
		}
	}
	return ""
}

func ksOneShot(en *comObj, id string, connect bool) error {
	p, err := windows.UTF16PtrFromString(id)
	if err != nil {
		return err
	}
	var dev, ks *comObj
	if err := en.call(5, uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&dev))); err != nil {
		return err
	}
	defer dev.release()
	if err := dev.call(3, uintptr(unsafe.Pointer(&iidKsControl)), clsctxAll, 0, uintptr(unsafe.Pointer(&ks))); err != nil {
		return err
	}
	defer ks.release()
	prop := ksProperty{set: ksPropsetBtAudio, id: 1, flags: 1} // ONESHOT_DISCONNECT, KSPROPERTY_TYPE_GET
	if connect {
		prop.id = 0 // ONESHOT_RECONNECT
	}
	var ret uint32
	return ks.call(3, uintptr(unsafe.Pointer(&prop)), unsafe.Sizeof(prop), 0, 0, uintptr(unsafe.Pointer(&ret)))
}
