package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// AlertConfig tunes the alert rules. Thresholds: 0 = default, negative = rule off.
type AlertConfig struct {
	Off        bool     `json:"off,omitempty"`        // no alerts at all
	CPU        float64  `json:"cpu,omitempty"`        // % for 5 min (95)
	Mem        float64  `json:"mem,omitempty"`        // % for 2 min (95)
	Disk       float64  `json:"disk,omitempty"`       // % full, any disk (90)
	CPUTemp    float64  `json:"cpu_temp,omitempty"`   // °C for 1 min (95)
	GPUTemp    float64  `json:"gpu_temp,omitempty"`   // °C for 1 min (87)
	Battery    *bool    `json:"battery,omitempty"`    // running on battery = power cut (default: on for servers)
	Containers *bool    `json:"containers,omitempty"` // container crashed / unhealthy (default: on with docker)
	Reboot     *bool    `json:"reboot,omitempty"`     // tell when the machine has just booted (default: on for servers)
	Ignore     []string `json:"ignore,omitempty"`     // container names or alert keys to never alert on
}

func thr(v, def float64) float64 {
	if v == 0 {
		return def
	}
	return v
}

func onOr(b *bool, def bool) bool {
	if b == nil {
		return def
	}
	return *b
}

// Alert is one event in the stream the phone app listens to.
type Alert struct {
	ID    int64  `json:"id"`
	Time  int64  `json:"time"`  // unix ms
	Key   string `json:"key"`   // what it is about: "cpu", "disk:/", "ct:postgres"; same key = same phone notification
	Level string `json:"level"` // "critical", "resolved" or "info"
	Title string `json:"title"`
	Text  string `json:"text"`
}

const alertKeep = 300

type ruleState struct{ overSince, underSince time.Time }

type Alerts struct {
	cfg *Config

	mu     sync.Mutex
	events []Alert
	active map[string]Alert
	lastID int64
	wake   chan struct{} // closed and replaced on every new event
	rules  map[string]*ruleState

	// containers
	killed  map[string]time.Time // id -> when docker (a user) stopped it
	started map[string]time.Time // key -> container came back, resolve once it stays up
}

func newAlerts(cfg *Config) *Alerts {
	return &Alerts{cfg: cfg, active: map[string]Alert{}, wake: make(chan struct{}), rules: map[string]*ruleState{},
		killed: map[string]time.Time{}, started: map[string]time.Time{}}
}

func (a *Alerts) ignored(s string) bool {
	for _, x := range a.cfg.Alerts.Ignore {
		if x == s {
			return true
		}
	}
	return false
}

// push adds an event; caller holds a.mu.
func (a *Alerts) push(key, level, title, text string) {
	if a.ignored(key) {
		return
	}
	now := time.Now()
	id := now.UnixMilli() // ids stay increasing across agent restarts, so the phone's "after" keeps working
	if id <= a.lastID {
		id = a.lastID + 1
	}
	a.lastID = id
	ev := Alert{ID: id, Time: now.UnixMilli(), Key: key, Level: level, Title: title, Text: text}
	a.events = append(a.events, ev)
	if len(a.events) > alertKeep {
		a.events = a.events[len(a.events)-alertKeep:]
	}
	switch level {
	case "critical":
		a.active[key] = ev
	case "resolved":
		delete(a.active, key)
	}
	logf("alert %s %s: %s", level, key, title)
	close(a.wake)
	a.wake = make(chan struct{})
}

func (a *Alerts) Fire(key, title, text string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.active[key]; !ok {
		a.push(key, "critical", title, text)
	}
}

func (a *Alerts) Resolve(key, title, text string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.active[key]; ok {
		a.push(key, "resolved", title, text)
	}
}

func (a *Alerts) Info(key, title, text string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.push(key, "info", title, text)
}

// level runs a threshold rule: fire after `over` held for overFor, resolve after `clear` held for clearFor.
func (a *Alerts) level(key string, over, clear bool, overFor, clearFor time.Duration, fire func() (string, string), res func() (string, string)) {
	a.mu.Lock()
	st := a.rules[key]
	if st == nil {
		st = &ruleState{}
		a.rules[key] = st
	}
	_, active := a.active[key]
	now := time.Now()
	doFire, doRes := false, false
	if over {
		st.underSince = time.Time{}
		if st.overSince.IsZero() {
			st.overSince = now
		}
		doFire = !active && now.Sub(st.overSince) >= overFor
	} else {
		st.overSince = time.Time{}
	}
	if clear {
		if st.underSince.IsZero() {
			st.underSince = now
		}
		doRes = active && now.Sub(st.underSince) >= clearFor
	} else {
		st.underSince = time.Time{}
	}
	a.mu.Unlock()
	if doFire {
		t, x := fire()
		a.Fire(key, t, x)
	}
	if doRes {
		t, x := res()
		a.Resolve(key, t, x)
	}
}

func dur(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%d s", int(d.Seconds()))
	}
	return fmt.Sprintf("%d min", int(d.Minutes()))
}

// Check runs the metric rules on one sample (every 2 s).
func (a *Alerts) Check(s Snapshot) {
	c := a.cfg.Alerts
	if c.Off || s.Time == 0 {
		return
	}
	n := a.cfg.Name
	if t := thr(c.CPU, 95); t > 0 {
		v := s.CPU.Percent
		a.level("cpu", v >= t, v < t-10, 5*time.Minute, time.Minute,
			func() (string, string) {
				return fmt.Sprintf("%s: CPU at %.0f%%", n, v), fmt.Sprintf("Above %.0f%% for %s.", t, dur(5*time.Minute))
			},
			func() (string, string) { return fmt.Sprintf("%s: CPU back to %.0f%%", n, v), "" })
	}
	if t := thr(c.Mem, 95); t > 0 && s.Mem.Total > 0 {
		v := s.Mem.Percent
		a.level("mem", v >= t, v < t-5, 2*time.Minute, time.Minute,
			func() (string, string) {
				x := fmt.Sprintf("%s of %s used for %s.", gb(s.Mem.Used), gb(s.Mem.Total), dur(2*time.Minute))
				if s.Mem.SwapTotal > 0 {
					x += fmt.Sprintf(" Swap %s used.", gb(s.Mem.SwapUsed))
				}
				return fmt.Sprintf("%s: memory at %.0f%%", n, v), x
			},
			func() (string, string) { return fmt.Sprintf("%s: memory back to %.0f%%", n, v), "" })
	}
	if t := thr(c.Disk, 90); t > 0 {
		for _, d := range s.Disks {
			d := d
			a.level("disk:"+d.Mount, d.Percent >= t, d.Percent < t-2, 30*time.Second, time.Minute,
				func() (string, string) {
					return fmt.Sprintf("%s: disk %s %.0f%% full", n, d.Mount, d.Percent), gb(d.Total-d.Used) + " free of " + gb(d.Total) + "."
				},
				func() (string, string) {
					return fmt.Sprintf("%s: disk %s back to %.0f%%", n, d.Mount, d.Percent), gb(d.Total-d.Used) + " free."
				})
		}
	}
	if t := thr(c.CPUTemp, 95); t > 0 && s.CPU.TempC != nil {
		v := *s.CPU.TempC
		a.level("cpu-temp", v >= t, v < t-10, time.Minute, time.Minute,
			func() (string, string) {
				return fmt.Sprintf("%s: CPU at %.0f °C", n, v), fmt.Sprintf("Above %.0f °C for a minute.", t)
			},
			func() (string, string) { return fmt.Sprintf("%s: CPU cooled to %.0f °C", n, v), "" })
	}
	if t := thr(c.GPUTemp, 87); t > 0 {
		for i, g := range s.GPUs {
			if g.TempC == nil {
				continue
			}
			v, name := *g.TempC, g.Name
			key := "gpu-temp"
			if i > 0 {
				key += strconv.Itoa(i)
			}
			a.level(key, v >= t, v < t-7, time.Minute, time.Minute,
				func() (string, string) {
					x := fmt.Sprintf("%s above %.0f °C for a minute.", name, t)
					if s.GPUProc != nil {
						x += " Running: " + procLabel(s.GPUProc) + "."
					}
					return fmt.Sprintf("%s: GPU at %.0f °C", n, v), x
				},
				func() (string, string) { return fmt.Sprintf("%s: GPU cooled to %.0f °C", n, v), "" })
		}
	}
	if onOr(c.Battery, a.cfg.Kind == "server") && s.Battery != nil {
		b := s.Battery
		onBat := b.Status == "Discharging"
		a.level("power", onBat, !onBat, 30*time.Second, 10*time.Second,
			func() (string, string) {
				return fmt.Sprintf("%s is on battery (%.0f%%)", n, b.Percent), "The charger is unplugged or the power is out."
			},
			func() (string, string) {
				return fmt.Sprintf("%s: power is back", n), fmt.Sprintf("Battery at %.0f%%.", b.Percent)
			})
		a.level("battery-low", onBat && b.Percent <= 20, !onBat || b.Percent > 25, 0, 10*time.Second,
			func() (string, string) {
				return fmt.Sprintf("%s battery at %.0f%%", n, b.Percent), "It will shut down soon unless power comes back."
			},
			func() (string, string) {
				return fmt.Sprintf("%s battery OK", n), fmt.Sprintf("%.0f%%, %s.", b.Percent, strings.ToLower(b.Status))
			})
	}
}

func procLabel(p *Proc) string {
	if p.Title != "" {
		return p.Title
	}
	return p.Name
}

func gb(b uint64) string {
	g := float64(b) / (1 << 30)
	if g < 10 {
		return fmt.Sprintf("%.1f GB", g)
	}
	return fmt.Sprintf("%.0f GB", g)
}

// Run starts the event-driven rules: boot notice and Docker container watching.
func (a *Alerts) Run(ctx context.Context, sampler *Sampler) {
	c := a.cfg.Alerts
	if c.Off {
		return
	}
	if onOr(c.Reboot, a.cfg.Kind == "server") {
		go func() {
			time.Sleep(5 * time.Second)
			if up := sampler.Snapshot().Host.Uptime; up > 0 && up < 600 {
				a.Info("boot", a.cfg.Name+" started up", fmt.Sprintf("It booted %s ago (power cut, crash or restart).", dur(time.Duration(up)*time.Second)))
			}
		}()
	}
	if a.cfg.Docker && onOr(c.Containers, true) {
		go a.watchDocker(ctx)
	}
}

var dockerStream = &http.Client{Transport: dockerHTTP.Transport} // no timeout: the events stream stays open

func (a *Alerts) watchDocker(ctx context.Context) {
	// containers already unhealthy when the agent starts
	if cs, err := dockerContainers(ctx); err == nil {
		for _, ct := range cs {
			if ct.State == "running" && strings.Contains(ct.Status, "(unhealthy)") && !a.ignored(ct.Name) {
				a.Fire("ct:"+ct.Name, fmt.Sprintf("%s: %s is unhealthy", a.cfg.Name, ct.Name), "Its health check is failing.")
			}
		}
	}
	go a.settleContainers(ctx)
	for ctx.Err() == nil {
		err := a.dockerEvents(ctx)
		if ctx.Err() != nil {
			return
		}
		logf("docker events: %v (retrying)", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(15 * time.Second):
		}
	}
}

func (a *Alerts) dockerEvents(ctx context.Context) error {
	f, _ := json.Marshal(map[string][]string{"type": {"container"}, "event": {"kill", "stop", "die", "oom", "start", "health_status", "destroy"}})
	req, _ := http.NewRequestWithContext(ctx, "GET", "http://docker/events?filters="+url.QueryEscape(string(f)), nil)
	resp, err := dockerStream.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("%s", resp.Status)
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		var ev struct {
			Action string `json:"Action"`
			Actor  struct {
				ID         string            `json:"ID"`
				Attributes map[string]string `json:"Attributes"`
			} `json:"Actor"`
		}
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue
		}
		a.onDocker(ev.Action, ev.Actor.ID, ev.Actor.Attributes)
	}
	return sc.Err()
}

func (a *Alerts) onDocker(action, id string, attr map[string]string) {
	name := attr["name"]
	if name == "" || a.ignored(name) {
		return
	}
	key, n := "ct:"+name, a.cfg.Name
	switch {
	case action == "kill" || action == "stop" || action == "destroy":
		// someone stopped it on purpose (docker stop / compose down): the following "die" is expected
		a.mu.Lock()
		a.killed[id] = time.Now()
		a.mu.Unlock()
	case action == "oom":
		a.Fire(key, fmt.Sprintf("%s: %s ran out of memory", n, name), "The kernel killed it (OOM).")
	case action == "die":
		a.mu.Lock()
		k, ok := a.killed[id]
		delete(a.killed, id)
		delete(a.started, key)
		a.mu.Unlock()
		code := attr["exitCode"]
		if (ok && time.Since(k) < 2*time.Minute) || code == "0" {
			return
		}
		a.Fire(key, fmt.Sprintf("%s: %s crashed", n, name), "It exited with code "+code+".")
	case action == "start":
		a.mu.Lock()
		if _, act := a.active[key]; act {
			a.started[key] = time.Now()
		}
		a.mu.Unlock()
	case strings.HasPrefix(action, "health_status"):
		st := strings.TrimSpace(strings.TrimPrefix(action, "health_status:"))
		if st == "unhealthy" {
			a.Fire(key, fmt.Sprintf("%s: %s is unhealthy", n, name), "Its health check is failing.")
		} else if st == "healthy" {
			a.Resolve(key, fmt.Sprintf("%s: %s is healthy again", n, name), "")
		}
	}
}

// settleContainers resolves a crashed container's alert once it has stayed up for a minute (not a restart loop).
func (a *Alerts) settleContainers(ctx context.Context) {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		var done []string
		a.mu.Lock()
		for key, at := range a.started {
			if time.Since(at) >= time.Minute {
				done = append(done, key)
				delete(a.started, key)
			}
		}
		for id, at := range a.killed {
			if time.Since(at) > 10*time.Minute {
				delete(a.killed, id)
			}
		}
		a.mu.Unlock()
		for _, key := range done {
			name := strings.TrimPrefix(key, "ct:")
			a.Resolve(key, fmt.Sprintf("%s: %s is running again", a.cfg.Name, name), "Up for a minute now.")
		}
	}
}

// ---- HTTP ----

func (a *Alerts) snapshot(after int64) (evs []Alert, active []Alert, last int64, wake chan struct{}) {
	a.mu.Lock()
	defer a.mu.Unlock()
	evs = []Alert{}
	for _, e := range a.events {
		if e.ID > after {
			evs = append(evs, e)
		}
	}
	active = make([]Alert, 0, len(a.active))
	for _, e := range a.active {
		active = append(active, e)
	}
	return evs, active, a.lastID, a.wake
}

// GET /v1/alerts?after=ID&wait=50: events after ID, waiting up to `wait` seconds for one (long poll).
func (a *Alerts) handle(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	after, err := strconv.ParseInt(q.Get("after"), 10, 64)
	if err != nil {
		after = -1
	}
	wait, _ := strconv.Atoi(q.Get("wait"))
	wait = min(max(wait, 0), 55)
	evs, active, last, wake := a.snapshot(after)
	if len(evs) == 0 && after >= 0 && wait > 0 {
		select {
		case <-wake:
			evs, active, last, _ = a.snapshot(after)
		case <-time.After(time.Duration(wait) * time.Second):
		case <-r.Context().Done():
			return
		}
	}
	writeJSON(w, 200, map[string]any{"events": evs, "active": active, "last": last, "on": !a.cfg.Alerts.Off})
}

func (a *Alerts) test(w http.ResponseWriter, r *http.Request) {
	a.Info("test", "Test alert from "+a.cfg.Name, "Alerts reach this phone. 👍")
	writeJSON(w, 200, map[string]bool{"ok": true})
}
