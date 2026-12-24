package main

// Public access (Tailscale Funnel) for the server: on/off and the IP allowlist, through the root-owned helper named
// in config "funnel" (magickite-funnel), run with `sudo -n`. The helper validates everything and keeps nginx in step.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

func (s *Server) runFunnel(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	var out bytes.Buffer
	c := command(ctx, "sudo", append([]string{"-n", s.cfg.Funnel}, args...)...)
	c.Stdout, c.Stderr = &out, &out
	err := c.Run()
	return out.Bytes(), err
}

func (s *Server) funnelState(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Funnel == "" {
		errJSON(w, 404, "public access is not set up on this machine")
		return
	}
	out, err := s.runFunnel("json")
	if err != nil || !json.Valid(out) {
		errJSON(w, 500, strings.TrimSpace(string(out)))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(out)
}

// POST /v1/funnel/{on|off|allow|unallow}; allow/unallow take {"ip": "…", "note": "…"}.
func (s *Server) funnelChange(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Funnel == "" {
		errJSON(w, 404, "public access is not set up on this machine")
		return
	}
	verb := r.PathValue("verb")
	var args []string
	switch verb {
	case "on", "off":
		args = []string{verb}
	case "allow", "unallow":
		var b struct{ IP, Note string }
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&b); err != nil || strings.TrimSpace(b.IP) == "" {
			errJSON(w, 400, "send {\"ip\": \"1.2.3.4\"}")
			return
		}
		ip := strings.TrimSpace(b.IP)
		if strings.HasPrefix(ip, "-") || len(ip) > 64 {
			errJSON(w, 400, "bad address")
			return
		}
		args = []string{verb, ip}
		if verb == "allow" {
			note := strings.Join(strings.Fields(b.Note), " ")
			if len(note) > 60 {
				note = note[:60]
			}
			if note != "" && !strings.HasPrefix(note, "-") {
				args = append(args, note)
			}
		}
	default:
		errJSON(w, 404, "unknown verb")
		return
	}
	logf("funnel %s", strings.Join(args, " "))
	if out, err := s.runFunnel(args...); err != nil {
		errJSON(w, 400, strings.TrimSpace(string(out)))
		return
	}
	s.funnelState(w, r)
}
