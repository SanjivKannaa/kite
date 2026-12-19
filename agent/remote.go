package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ---- screen ----

var screenMu sync.Mutex

// GET /v1/screen?w=1280&q=60&m=all|primary → one JPEG frame. Clients poll it for a live view.
func (s *Server) screen(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.screenOn() || !screenSupported {
		errJSON(w, 404, "screen viewing is off on this machine")
		return
	}
	q := r.URL.Query()
	maxW, _ := strconv.Atoi(q.Get("w"))
	if maxW <= 0 || maxW > 3840 {
		maxW = 1280
	}
	qual, _ := strconv.Atoi(q.Get("q"))
	if qual < 20 || qual > 95 {
		qual = 60
	}
	screenMu.Lock() // one capture at a time
	img, err := captureScreen(maxW, qual, q.Get("m") == "primary")
	screenMu.Unlock()
	if err != nil {
		errJSON(w, 500, err.Error())
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(img)
}

// ---- remote control ----

// InputEvent: t = move | down | up | click | scroll | text | key.
// x, y are 0..1 within the picture the client sees (all monitors, or the primary one if m = "primary").
type InputEvent struct {
	T string  `json:"t"`
	X float64 `json:"x"`
	Y float64 `json:"y"`
	B string  `json:"b,omitempty"` // left | right | middle
	N int     `json:"n,omitempty"` // scroll notches, + = up
	S string  `json:"s,omitempty"` // text to type
	K string  `json:"k,omitempty"` // key or combo: enter, esc, ctrl+c, alt+tab, win+d …
}

var inputMu sync.Mutex

func (s *Server) input(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.controlOn() || !screenSupported {
		errJSON(w, 403, "remote control is off on this machine (control: false)")
		return
	}
	var body struct {
		M      string       `json:"m"`
		Events []InputEvent `json:"events"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body); err != nil || len(body.Events) > 200 {
		errJSON(w, 400, "bad json")
		return
	}
	inputMu.Lock()
	defer inputMu.Unlock()
	for _, e := range body.Events {
		if len(e.S) > 2000 {
			errJSON(w, 400, "text too long")
			return
		}
		if err := sendInput(e, body.M == "primary"); err != nil {
			errJSON(w, 400, err.Error())
			return
		}
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// ---- Wake-on-LAN ----

type LAN struct {
	Iface string `json:"iface"`
	MAC   string `json:"mac"`
	IP    string `json:"ip"`
	Mask  string `json:"mask"`
	Wired bool   `json:"wired"`
}

// lanInfo: the physical LAN interface (private IPv4, not Tailscale/virtual), so the phone can ask the server to wake us.
func lanInfo() *LAN {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var best *LAN
	for _, i := range ifs {
		n := strings.ToLower(i.Name)
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 || len(i.HardwareAddr) != 6 {
			continue
		}
		skip := false
		for _, bad := range []string{"vethernet", "virtual", "vmware", "vbox", "tailscale", "bluetooth", "docker", "br-", "veth", "wsl", "hyper-v", "loopback", "zerotier", "tap", "tun"} {
			if strings.Contains(n, bad) {
				skip = true
			}
		}
		if skip {
			continue
		}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok || ipn.IP.To4() == nil || !ipn.IP.IsPrivate() {
				continue
			}
			wired := !(strings.Contains(n, "wi-fi") || strings.Contains(n, "wifi") || strings.Contains(n, "wlan") || strings.Contains(n, "wireless") || strings.HasPrefix(n, "wl"))
			l := &LAN{Iface: i.Name, MAC: i.HardwareAddr.String(), IP: ipn.IP.String(), Mask: net.IP(ipn.Mask).String(), Wired: wired}
			if best == nil || (wired && !best.Wired) {
				best = l
			}
		}
	}
	return best
}

func (s *Server) wake(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.Wake {
		errJSON(w, 403, "this machine does not send wake packets (wake: false)")
		return
	}
	var body struct {
		MAC string `json:"mac"`
		IP  string `json:"ip"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&body); err != nil {
		errJSON(w, 400, "bad json")
		return
	}
	mac, err := net.ParseMAC(body.MAC)
	if err != nil || len(mac) != 6 {
		errJSON(w, 400, "bad mac")
		return
	}
	n, err := sendMagic(mac, net.ParseIP(body.IP))
	if err != nil && n == 0 {
		errJSON(w, 502, err.Error())
		return
	}
	logf("wake %s: %d packets", mac, n)
	writeJSON(w, 200, map[string]any{"ok": true, "packets": n})
}

// sendMagic sends the magic packet (6×FF + 16×MAC) to the limited broadcast, to every local subnet broadcast
// and directly to the target's last IP, on ports 9 and 7, three times.
func sendMagic(mac net.HardwareAddr, lastIP net.IP) (int, error) {
	pkt := make([]byte, 0, 102)
	for i := 0; i < 6; i++ {
		pkt = append(pkt, 0xff)
	}
	for i := 0; i < 16; i++ {
		pkt = append(pkt, mac...)
	}
	targets := []net.IP{net.IPv4bcast}
	if ifs, err := net.Interfaces(); err == nil {
		for _, i := range ifs {
			if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagBroadcast == 0 {
				continue
			}
			addrs, _ := i.Addrs()
			for _, a := range addrs {
				if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil && ipn.IP.IsPrivate() && !strings.HasPrefix(i.Name, "docker") && !strings.HasPrefix(i.Name, "br-") {
					b := make(net.IP, 4)
					ip4, m := ipn.IP.To4(), ipn.Mask
					for k := 0; k < 4; k++ {
						b[k] = ip4[k] | ^m[len(m)-4+k]
					}
					targets = append(targets, b)
				}
			}
		}
	}
	if lastIP != nil && lastIP.To4() != nil && lastIP.IsPrivate() {
		targets = append(targets, lastIP.To4())
	}
	conn, err := broadcastConn()
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	sent := 0
	var lastErr error
	for round := 0; round < 3; round++ {
		for _, t := range targets {
			for _, port := range []int{9, 7} {
				if _, err := conn.WriteTo(pkt, &net.UDPAddr{IP: t, Port: port}); err != nil {
					lastErr = err
				} else {
					sent++
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if sent == 0 && lastErr == nil {
		lastErr = fmt.Errorf("no packets sent")
	}
	return sent, lastErr
}
