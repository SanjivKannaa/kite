package main

import (
	"context"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"time"

	qrcode "github.com/skip2/go-qrcode"
)

const version = "0.7.0"

//go:embed web
var webFS embed.FS

type Server struct {
	cfg     *Config
	sampler *Sampler
	actions *Actions
	alerts  *Alerts
	bt      *Bluetooth
	tsAddr  func() string // current tailnet address, "" if none
}

func lower(s string) string { return strings.ToLower(s) }

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func errJSON(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func isLoopback(remote string) bool {
	h, _, err := net.SplitHostPort(remote)
	if err != nil {
		return false
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// localUI: the Windows dashboard, opened on this machine. Requires the loopback socket, a loopback Host header
// (stops DNS rebinding), no proxy headers, and the X-Kite header (a page on another site can't send it: no CORS).
func (s *Server) localUI(r *http.Request) bool {
	if !s.cfg.LocalUI || !isLoopback(r.RemoteAddr) || r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("X-Real-IP") != "" {
		return false
	}
	h := r.Host
	if hh, _, err := net.SplitHostPort(h); err == nil {
		h = hh
	}
	return (h == "127.0.0.1" || h == "localhost") && r.Header.Get("X-Kite") == "1"
}

func (s *Server) tokenOK(r *http.Request) bool {
	t := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	return t != "" && subtle.ConstantTimeCompare([]byte(t), []byte(s.cfg.Token)) == 1
}

func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.tokenOK(r) && !s.localUI(r) {
			time.Sleep(300 * time.Millisecond)
			errJSON(w, http.StatusUnauthorized, "token required")
			return
		}
		next(w, r)
	}
}

func (s *Server) localOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.localUI(r) {
			errJSON(w, http.StatusForbidden, "only from the dashboard on this machine")
			return
		}
		next(w, r)
	}
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	sub, _ := fs.Sub(webFS, "web")
	mux.Handle("/", http.FileServerFS(sub))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok\n")) })

	mux.HandleFunc("GET /v1/info", s.auth(s.info))
	mux.HandleFunc("GET /v1/metrics", s.auth(func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, s.sampler.Snapshot()) }))
	mux.HandleFunc("GET /v1/history", s.auth(func(w http.ResponseWriter, r *http.Request) {
		since, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
		writeJSON(w, 200, s.sampler.History(since))
	}))
	mux.HandleFunc("GET /v1/processes", s.auth(func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, s.sampler.Processes()) }))
	mux.HandleFunc("POST /v1/processes/{pid}/kill", s.auth(func(w http.ResponseWriter, r *http.Request) {
		if !s.cfg.AllowKill {
			errJSON(w, 403, "ending processes is turned off on this machine (allow_kill)")
			return
		}
		if err := killProcess(r.PathValue("pid")); err != nil {
			errJSON(w, 400, err.Error())
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
	}))
	mux.HandleFunc("GET /v1/containers", s.auth(func(w http.ResponseWriter, r *http.Request) {
		if !s.cfg.Docker {
			writeJSON(w, 200, []Container{})
			return
		}
		cs, err := dockerContainers(r.Context())
		if err != nil {
			errJSON(w, 502, err.Error())
			return
		}
		writeJSON(w, 200, cs)
	}))
	mux.HandleFunc("POST /v1/containers/{id}/{verb}", s.auth(func(w http.ResponseWriter, r *http.Request) {
		verb, id := r.PathValue("verb"), r.PathValue("id")
		if !s.cfg.Docker || (verb != "start" && verb != "stop" && verb != "restart") || strings.ContainsAny(id, "/?#.") {
			errJSON(w, 400, "bad request")
			return
		}
		logf("container %s %s", verb, id)
		ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		defer cancel()
		if err := dockerAction(ctx, id, verb); err != nil {
			errJSON(w, 502, err.Error())
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
	}))
	mux.HandleFunc("POST /v1/actions/{id}", s.auth(func(w http.ResponseWriter, r *http.Request) {
		j, err := s.actions.Run(r.PathValue("id"))
		if err != nil {
			errJSON(w, 404, err.Error())
			return
		}
		writeJSON(w, 200, j)
	}))
	mux.HandleFunc("GET /v1/jobs", s.auth(func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, s.actions.Jobs()) }))
	mux.HandleFunc("GET /v1/pair", s.auth(s.pair))
	mux.HandleFunc("GET /v1/screen", s.auth(s.screen))
	mux.HandleFunc("POST /v1/wake", s.auth(s.wake))
	mux.HandleFunc("POST /v1/input", s.auth(s.input))
	mux.HandleFunc("GET /v1/bluetooth", s.auth(s.bluetoothState))
	mux.HandleFunc("POST /v1/bluetooth/scan", s.auth(s.bluetoothScan))
	mux.HandleFunc("POST /v1/bluetooth/{id}/{verb}", s.auth(s.bluetoothDo))
	mux.HandleFunc("GET /v1/alerts", s.auth(s.alerts.handle))
	mux.HandleFunc("POST /v1/alerts/test", s.auth(s.alerts.test))
	mux.HandleFunc("GET /v1/funnel", s.auth(s.funnelState))
	mux.HandleFunc("POST /v1/funnel/{verb}", s.auth(s.funnelChange))

	// Local dashboard only: other machines (peers) shown through this agent, so their tokens never reach the browser.
	mux.HandleFunc("GET /v1/peers", s.localOnly(func(w http.ResponseWriter, r *http.Request) {
		names := []map[string]string{}
		for _, p := range s.cfg.peers() {
			names = append(names, map[string]string{"name": p.Name, "url": p.URL})
		}
		writeJSON(w, 200, names)
	}))
	mux.HandleFunc("POST /v1/peers", s.localOnly(s.addPeer))
	mux.HandleFunc("DELETE /v1/peers/{name}", s.localOnly(func(w http.ResponseWriter, r *http.Request) {
		if err := s.cfg.removePeer(r.PathValue("name")); err != nil {
			errJSON(w, 500, err.Error())
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
	}))
	mux.HandleFunc("/peer/{name}/v1/", s.localOnly(s.proxyPeer))
	return logRequests(mux)
}

func logRequests(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			logf("%s %s from %s", r.Method, r.URL.Path, r.RemoteAddr)
		}
		h.ServeHTTP(w, r)
	})
}

func (s *Server) info(w http.ResponseWriter, r *http.Request) {
	acts := make([]Action, 0, len(s.actions.list))
	for _, a := range s.actions.list {
		a.Cmd = nil // clients don't need the command lines
		acts = append(acts, a)
	}
	writeJSON(w, 200, map[string]any{
		"name": s.cfg.Name, "kind": s.cfg.Kind, "os": runtime.GOOS, "version": version,
		"docker": s.cfg.Docker, "allowKill": s.cfg.AllowKill, "actions": acts, "local": s.localUI(r),
		"screen": s.cfg.screenOn() && screenSupported, "control": s.cfg.controlOn() && screenSupported, "wake": s.cfg.Wake, "lan": lanInfo(),
		"alerts": !s.cfg.Alerts.Off, "bluetooth": s.cfg.bluetoothOn(), "funnel": s.cfg.Funnel != "",
	})
}

func (s *Server) myURL() string {
	if s.cfg.PublicURL != "" {
		return strings.TrimRight(s.cfg.PublicURL, "/")
	}
	for _, l := range s.cfg.Listen {
		if strings.HasPrefix(l, "tailscale:") {
			if a := s.tsAddr(); a != "" {
				return "http://" + net.JoinHostPort(a, strings.TrimPrefix(l, "tailscale:"))
			}
		}
	}
	return ""
}

func pairLink(name, u, token string) string {
	q := url.Values{"name": {name}, "url": {u}, "token": {token}}
	return "kite://add?" + q.Encode()
}

func (s *Server) pair(w http.ResponseWriter, r *http.Request) {
	u := s.myURL()
	if u == "" {
		errJSON(w, 409, "no address for phones yet: set public_url, or wait for Tailscale to come up")
		return
	}
	link := pairLink(s.cfg.Name, u, s.cfg.Token)
	png, err := qrcode.Encode(link, qrcode.Medium, 320)
	if err != nil {
		errJSON(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]string{"link": link, "url": u, "qr": "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)})
}

func parsePairLink(link string) (Peer, error) {
	u, err := url.Parse(strings.TrimSpace(link))
	if err != nil || u.Scheme != "kite" {
		return Peer{}, fmt.Errorf("not a kite:// pairing link")
	}
	q := u.Query()
	p := Peer{Name: q.Get("name"), URL: strings.TrimRight(q.Get("url"), "/"), Token: q.Get("token")}
	pu, err := url.Parse(p.URL)
	if p.Name == "" || p.Token == "" || err != nil || (pu.Scheme != "http" && pu.Scheme != "https") || pu.Host == "" {
		return Peer{}, fmt.Errorf("pairing link is missing name, url or token")
	}
	return p, nil
}

func (s *Server) addPeer(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Link string `json:"link"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
		errJSON(w, 400, "bad json")
		return
	}
	p, err := parsePairLink(body.Link)
	if err != nil {
		errJSON(w, 400, err.Error())
		return
	}
	// check it before saving
	req, _ := http.NewRequestWithContext(r.Context(), "GET", p.URL+"/v1/info", nil)
	req.Header.Set("Authorization", "Bearer "+p.Token)
	resp, err := peerClient.Do(req)
	if err != nil {
		errJSON(w, 502, "can't reach "+p.URL+": "+err.Error())
		return
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		errJSON(w, 502, p.URL+" answered "+resp.Status)
		return
	}
	if err := s.cfg.setPeer(p); err != nil {
		errJSON(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]string{"name": p.Name})
}

var peerClient = &http.Client{Timeout: 10 * time.Second}

func (s *Server) proxyPeer(w http.ResponseWriter, r *http.Request) {
	var peer *Peer
	for _, p := range s.cfg.peers() {
		if p.Name == r.PathValue("name") {
			peer = &p
			break
		}
	}
	if peer == nil {
		errJSON(w, 404, "no such machine")
		return
	}
	target, err := url.Parse(peer.URL)
	if err != nil {
		errJSON(w, 500, "bad peer url")
		return
	}
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.URL.Path = strings.TrimRight(target.Path, "/") + strings.TrimPrefix(r.URL.Path, "/peer/"+peer.Name)
			pr.Out.URL.RawPath = ""
			pr.Out.Host = target.Host
			pr.Out.Header.Del("X-Kite")
			pr.Out.Header.Set("Authorization", "Bearer "+peer.Token)
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) { errJSON(w, 502, err.Error()) },
	}
	rp.ServeHTTP(w, r)
}
