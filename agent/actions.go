package main

import (
	"bytes"
	"context"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/process"
)

type Job struct {
	ID       int       `json:"id"`
	Action   string    `json:"action"`
	Label    string    `json:"label"`
	Started  time.Time `json:"started"`
	Done     bool      `json:"done"`
	OK       bool      `json:"ok"`
	Output   string    `json:"output"`
	Duration float64   `json:"durationSec,omitempty"`
}

type Actions struct {
	cfg  *Config
	list []Action

	mu   sync.Mutex
	jobs []*Job
	next int
}

func newActions(cfg *Config) *Actions {
	a := &Actions{cfg: cfg}
	if cfg.Builtins {
		a.list = append(a.list, builtinActions()...)
	}
	for _, x := range cfg.Actions {
		if x.ID != "" && len(x.Cmd) > 0 {
			if x.Group == "" {
				x.Group = "Custom"
			}
			a.list = append(a.list, x)
		}
	}
	return a
}

func (a *Actions) find(id string) (Action, bool) {
	for _, x := range a.list {
		if x.ID == id {
			return x, true
		}
	}
	return Action{}, false
}

// Run starts the action and waits up to 20 s; longer jobs keep running and show up in Jobs().
func (a *Actions) Run(id string) (*Job, error) {
	x, ok := a.find(id)
	if !ok {
		return nil, fmt.Errorf("unknown action %q", id)
	}
	a.mu.Lock()
	a.next++
	j := &Job{ID: a.next, Action: x.ID, Label: x.Label, Started: time.Now()}
	a.jobs = append(a.jobs, j)
	if len(a.jobs) > 30 {
		a.jobs = a.jobs[len(a.jobs)-30:]
	}
	a.mu.Unlock()
	logf("action %s (%s)", x.ID, x.Label)

	done := make(chan struct{})
	go func() {
		defer close(done)
		var out string
		var err error
		if x.builtin != nil {
			err = x.builtin()
		} else {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
			defer cancel()
			var buf bytes.Buffer
			c := command(ctx, x.Cmd[0], x.Cmd[1:]...)
			c.Stdout, c.Stderr = &buf, &buf
			err = c.Run()
			out = buf.String()
		}
		if len(out) > 8000 {
			out = "…" + out[len(out)-8000:]
		}
		if err != nil {
			out += "\n" + err.Error()
		}
		a.mu.Lock()
		j.Done, j.OK, j.Output, j.Duration = true, err == nil, out, r1(time.Since(j.Started).Seconds())
		a.mu.Unlock()
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
	}
	return a.job(j.ID), nil
}

func (a *Actions) job(id int) *Job {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, j := range a.jobs {
		if j.ID == id {
			c := *j
			return &c
		}
	}
	return nil
}

func (a *Actions) Jobs() []Job {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]Job, 0, len(a.jobs))
	for i := len(a.jobs) - 1; i >= 0; i-- {
		out = append(out, *a.jobs[i])
	}
	return out
}

// processes that must never be ended from a phone
var protectedProcs = map[string]bool{
	"system": true, "smss.exe": true, "csrss.exe": true, "wininit.exe": true, "winlogon.exe": true, "services.exe": true,
	"lsass.exe": true, "svchost.exe": true, "dwm.exe": true, "kite.exe": true, "kite": true, "init": true, "systemd": true,
	"dockerd": true, "containerd": true, "sshd": true, "tailscaled": true, "tailscaled.exe": true,
}

func killProcess(pidStr string) error {
	pid, err := strconv.Atoi(pidStr)
	if err != nil || pid <= 4 {
		return fmt.Errorf("bad pid")
	}
	p, err := process.NewProcess(int32(pid))
	if err != nil {
		return err
	}
	name, _ := p.Name()
	if protectedProcs[lower(name)] {
		return fmt.Errorf("%s is protected", name)
	}
	logf("kill pid %d (%s)", pid, name)
	return p.Kill()
}
