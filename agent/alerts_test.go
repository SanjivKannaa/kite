package main

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"
)

func TestAlertRulesAndLongPoll(t *testing.T) {
	cfg := &Config{Name: "box", Kind: "server"}
	a := newAlerts(cfg)
	disk := func(p float64) Snapshot {
		return Snapshot{Time: 1, Disks: []Disk{{Mount: "/", Total: 100 << 30, Used: uint64(p) << 30, Percent: p}}}
	}
	// hold the rule's timers back so they count as elapsed
	a.Check(disk(95))
	a.rules["disk:/"].overSince = time.Now().Add(-time.Minute)
	a.Check(disk(95))
	if _, ok := a.active["disk:/"]; !ok {
		t.Fatal("disk alert did not fire")
	}
	a.Check(disk(95)) // no duplicate
	if len(a.events) != 1 {
		t.Fatalf("events = %d", len(a.events))
	}
	first := a.events[0].ID

	// long poll: blocks until the resolve arrives
	done := make(chan map[string]any)
	go func() {
		rec := httptest.NewRecorder()
		a.handle(rec, httptest.NewRequest("GET", "/v1/alerts?after="+itoa(first)+"&wait=5", nil))
		var m map[string]any
		json.Unmarshal(rec.Body.Bytes(), &m)
		done <- m
	}()
	time.Sleep(100 * time.Millisecond)
	a.Check(disk(50))
	a.rules["disk:/"].underSince = time.Now().Add(-2 * time.Minute)
	a.Check(disk(50))
	select {
	case m := <-done:
		evs := m["events"].([]any)
		if len(evs) != 1 || evs[0].(map[string]any)["level"] != "resolved" || len(m["active"].([]any)) != 0 {
			t.Fatalf("got %v", m)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("long poll did not wake")
	}

	// containers: user stop is quiet, crash alerts, staying up resolves
	a.onDocker("kill", "id1", map[string]string{"name": "pg"})
	a.onDocker("die", "id1", map[string]string{"name": "pg", "exitCode": "143"})
	if _, ok := a.active["ct:pg"]; ok {
		t.Fatal("stopped container alerted")
	}
	a.onDocker("die", "id2", map[string]string{"name": "api", "exitCode": "1"})
	if _, ok := a.active["ct:api"]; !ok {
		t.Fatal("crash did not alert")
	}
	a.onDocker("health_status: unhealthy", "id3", map[string]string{"name": "db"})
	a.onDocker("health_status: healthy", "id3", map[string]string{"name": "db"})
	if _, ok := a.active["ct:db"]; ok {
		t.Fatal("healthy did not resolve")
	}
	cfg.Alerts.Ignore = []string{"noisy"}
	a.onDocker("die", "id4", map[string]string{"name": "noisy", "exitCode": "1"})
	if _, ok := a.active["ct:noisy"]; ok {
		t.Fatal("ignored container alerted")
	}
}

func itoa(i int64) string { b, _ := json.Marshal(i); return string(b) }
