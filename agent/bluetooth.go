package main

// Bluetooth: devices paired with this machine, their battery, and connect / disconnect.
// The OS part (btBackend) is in bluetooth_linux.go (BlueZ over D-Bus) and bluetooth_windows.go.

import (
	"context"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

type BTDevice struct {
	ID            string `json:"id"` // address, "AA:BB:CC:DD:EE:FF"
	Name          string `json:"name"`
	Kind          string `json:"kind"` // headset, headphones, speaker, mouse, keyboard, gamepad, pen, phone, watch, computer, other
	LE            bool   `json:"le"`   // Bluetooth Low Energy
	Paired        bool   `json:"paired"`
	Connected     bool   `json:"connected"`
	Battery       *int   `json:"battery,omitempty"` // %, the last known value when the device is not connected
	Vendor        string `json:"vendor,omitempty"`
	RSSI          *int   `json:"rssi,omitempty"`     // dBm, while scanning
	LastSeen      int64  `json:"lastSeen,omitempty"` // unix ms
	CanConnect    bool   `json:"canConnect"`
	CanDisconnect bool   `json:"canDisconnect"`
	Hint          string `json:"hint,omitempty"` // why a button is missing
}

type BTState struct {
	Available bool       `json:"available"`
	On        bool       `json:"on"`
	Adapter   string     `json:"adapter,omitempty"`
	Address   string     `json:"address,omitempty"`
	Error     string     `json:"error,omitempty"`
	CanPair   bool       `json:"canPair"` // scan, pair and forget work here (Linux)
	Scanning  bool       `json:"scanning"`
	Devices   []BTDevice `json:"devices"`
}

type btBackend interface {
	state(ctx context.Context) BTState
	do(ctx context.Context, id, verb string) error // connect, disconnect; pair and forget if CanPair
	scan(ctx context.Context) error
}

// Bluetooth caches the state for a moment: the dashboard, the phone and the desktop widget all ask for it.
type Bluetooth struct {
	back btBackend
	mu   sync.Mutex
	last BTState
	at   time.Time
	op   sync.Mutex // one connect/disconnect at a time
}

var fakeBT btBackend // set only by the "fakebt" test build

func newBluetooth() *Bluetooth {
	if fakeBT != nil {
		return &Bluetooth{back: fakeBT}
	}
	return &Bluetooth{back: newBTBackend()}
}

func (b *Bluetooth) State(ctx context.Context, maxAge time.Duration) BTState {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.at.IsZero() && time.Since(b.at) < maxAge {
		return b.last
	}
	st := b.back.state(ctx)
	if st.Devices == nil {
		st.Devices = []BTDevice{}
	}
	sort.SliceStable(st.Devices, func(i, j int) bool {
		x, y := st.Devices[i], st.Devices[j]
		if x.Connected != y.Connected {
			return x.Connected
		}
		if x.Paired != y.Paired {
			return x.Paired
		}
		return strings.ToLower(x.Name) < strings.ToLower(y.Name)
	})
	b.last, b.at = st, time.Now()
	return st
}

func (b *Bluetooth) Do(ctx context.Context, id, verb string) error {
	b.op.Lock()
	defer b.op.Unlock()
	return b.back.do(ctx, id, verb)
}

var btAddr = regexp.MustCompile(`^([0-9A-F]{2}:){5}[0-9A-F]{2}$`)

func (s *Server) bluetoothState(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.bluetoothOn() {
		errJSON(w, 404, "Bluetooth is turned off in this machine's kite config")
		return
	}
	writeJSON(w, 200, s.bt.State(r.Context(), 2*time.Second))
}

func (s *Server) bluetoothScan(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.bluetoothOn() {
		errJSON(w, 404, "Bluetooth is turned off in this machine's kite config")
		return
	}
	if err := s.bt.back.scan(r.Context()); err != nil {
		errJSON(w, 502, err.Error())
		return
	}
	writeJSON(w, 200, s.bt.State(r.Context(), 0))
}

// POST /v1/bluetooth/{id}/{connect|disconnect|pair|forget}: answers with the new state.
func (s *Server) bluetoothDo(w http.ResponseWriter, r *http.Request) {
	id, verb := strings.ToUpper(r.PathValue("id")), r.PathValue("verb")
	if !s.cfg.bluetoothOn() {
		errJSON(w, 404, "Bluetooth is turned off in this machine's kite config")
		return
	}
	if !btAddr.MatchString(id) || (verb != "connect" && verb != "disconnect" && verb != "pair" && verb != "forget") {
		errJSON(w, 400, "bad request")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 28*time.Second) // the phone gives up at 30 s
	defer cancel()
	if err := s.bt.Do(ctx, id, verb); err != nil {
		logf("bluetooth %s %s: %v", verb, id, err)
		errJSON(w, 502, err.Error())
		return
	}
	writeJSON(w, 200, s.bt.State(r.Context(), 0))
}

// btKindFromClass maps the classic "class of device" number.
func btKindFromClass(c uint32) string {
	minor := c >> 2 & 0x3f
	switch c >> 8 & 0x1f {
	case 1:
		return "computer"
	case 2:
		return "phone"
	case 4:
		switch minor {
		case 1, 2:
			return "headset"
		case 5, 7, 8, 10:
			return "speaker"
		}
		return "headphones"
	case 5:
		switch {
		case minor&0x0f == 1 || minor&0x0f == 2:
			return "gamepad"
		case minor&0x10 != 0:
			return "keyboard"
		case minor&0x20 != 0:
			return "mouse"
		}
	case 7:
		return "watch"
	}
	return "other"
}

// btKindFromName is the last resort: many Low Energy devices don't say what they are.
func btKindFromName(n string) string {
	n = strings.ToLower(n)
	for _, p := range [][2]string{
		{"mouse", "mouse"}, {"keyboard", "keyboard"}, {"controller", "gamepad"}, {"gamepad", "gamepad"}, {"dualsense", "gamepad"},
		{"buds", "headset"}, {"airpods", "headset"}, {"airdopes", "headset"}, {"headset", "headset"}, {"headphone", "headphones"},
		{"earphone", "headset"}, {"speaker", "speaker"}, {"soundbar", "speaker"}, {"watch", "watch"}, {"band", "watch"}, {"pen", "pen"}, {"phone", "phone"},
	} {
		if strings.Contains(n, p[0]) {
			return p[1]
		}
	}
	return "other"
}
