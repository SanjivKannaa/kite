package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// ---- NVIDIA via nvidia-smi (PC only; the server config keeps gpu = "none") ----

func nvidiaSMIPath() string {
	if p, err := exec.LookPath("nvidia-smi"); err == nil {
		return p
	}
	for _, p := range []string{`C:\Windows\System32\nvidia-smi.exe`, `C:\Program Files\NVIDIA Corporation\NVSMI\nvidia-smi.exe`} {
		if fileExists(p) {
			return p
		}
	}
	return ""
}

func optF(s string) *float64 {
	s = strings.TrimSpace(s)
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return nil
	}
	v = r1(v)
	return &v
}

func nvidiaGPUs(ctx context.Context, smi string) []GPU {
	cmd := command(ctx, smi, "--query-gpu=name,utilization.gpu,memory.used,memory.total,temperature.gpu,power.draw,power.limit,clocks.gr,clocks.mem,fan.speed",
		"--format=csv,noheader,nounits")
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	var gpus []GPU
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Split(line, ",")
		if len(f) < 10 {
			continue
		}
		g := GPU{Name: strings.TrimSpace(f[0]), Source: "nvidia-smi"}
		if v := optF(f[1]); v != nil {
			g.Util = *v
		}
		if v := optF(f[2]); v != nil {
			g.MemUsedMB = *v
		}
		if v := optF(f[3]); v != nil {
			g.MemTotalMB = *v
		}
		g.TempC, g.PowerW, g.PowerLimitW, g.ClockMHz, g.MemClockMHz, g.FanPct = optF(f[4]), optF(f[5]), optF(f[6]), optF(f[7]), optF(f[8]), optF(f[9])
		gpus = append(gpus, g)
	}
	return gpus
}

// ---- LibreHardwareMonitor (optional, Windows): CPU/GPU temperatures and fans, which Windows does not expose ----

type lhmNode struct {
	Text     string    `json:"Text"`
	Value    string    `json:"Value"`
	SensorID string    `json:"SensorId"`
	Type     string    `json:"Type"`
	ImageURL string    `json:"ImageURL"`
	Children []lhmNode `json:"Children"`
}

type lhmData struct {
	CPUTemp *float64
	GPUTemp *float64
	GPUHot  *float64
	Temps   []Temp
	Fans    []Fan
}

var lhmClient = &http.Client{Timeout: 800 * time.Millisecond}

func lhmRead(ctx context.Context, url string) *lhmData {
	req, _ := http.NewRequestWithContext(ctx, "GET", url, nil)
	resp, err := lhmClient.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	var root lhmNode
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&root); err != nil {
		return nil
	}
	d := &lhmData{}
	var walk func(n lhmNode, hw string, hwImg string)
	walk = func(n lhmNode, hw, hwImg string) {
		if len(n.Children) > 0 {
			if strings.Contains(n.ImageURL, "images_icon/") && !strings.Contains(n.ImageURL, "computer") &&
				!strings.Contains(n.ImageURL, "temperature") && !strings.Contains(n.ImageURL, "fan") {
				hw, hwImg = n.Text, n.ImageURL
			}
			for _, c := range n.Children {
				walk(c, hw, hwImg)
			}
			return
		}
		v := lhmValue(n.Value)
		if v == nil {
			return
		}
		id := strings.ToLower(n.SensorID)
		isTemp := strings.Contains(n.Value, "°C") || strings.Contains(id, "/temperature/")
		isFan := strings.Contains(n.Value, "RPM") || strings.Contains(id, "/fan/")
		low := strings.ToLower(n.Text)
		cpuHW := strings.Contains(id, "cpu/") || strings.Contains(hwImg, "cpu")
		gpuHW := strings.Contains(id, "/gpu") || strings.Contains(hwImg, "nvidia") || strings.Contains(hwImg, "ati") || strings.Contains(hwImg, "gpu")
		switch {
		case isTemp:
			if *v <= 0 || *v > 150 {
				return
			}
			if cpuHW && d.CPUTemp == nil && (strings.Contains(low, "package") || strings.Contains(low, "tctl") || strings.Contains(low, "tdie")) {
				d.CPUTemp = v
			}
			if gpuHW && d.GPUTemp == nil && (low == "gpu core" || low == "gpu") {
				d.GPUTemp = v
			}
			if gpuHW && d.GPUHot == nil && strings.Contains(low, "hot spot") {
				d.GPUHot = v
			}
			if strings.Contains(low, "core #") || strings.Contains(low, "distance to") {
				return // per-core noise
			}
			if len(d.Temps) < 14 {
				d.Temps = append(d.Temps, Temp{Label: strings.TrimSpace(shortHW(hw) + " " + n.Text), C: *v})
			}
		case isFan:
			if *v > 0 && len(d.Fans) < 10 {
				d.Fans = append(d.Fans, Fan{Label: strings.TrimSpace(shortHW(hw) + " " + n.Text), RPM: *v})
			}
		}
	}
	walk(root, "", "")
	return d
}

func shortHW(s string) string {
	if len(s) > 22 {
		f := strings.Fields(s)
		if len(f) > 3 {
			return strings.Join(f[:3], " ")
		}
	}
	return s
}

func lhmValue(s string) *float64 {
	s = strings.TrimSpace(s)
	end := 0
	for end < len(s) && (s[end] >= '0' && s[end] <= '9' || s[end] == '.' || s[end] == ',' || s[end] == '-') {
		end++
	}
	return optF(strings.ReplaceAll(s[:end], ",", "."))
}

// ---- Docker (server) over the unix socket, no SDK ----

var dockerHTTP = &http.Client{
	Timeout: 30 * time.Second,
	Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", "/var/run/docker.sock")
	}},
}

type Container struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Image   string `json:"image"`
	State   string `json:"state"`
	Status  string `json:"status"`
	Project string `json:"project,omitempty"`
}

func dockerContainers(ctx context.Context) ([]Container, error) {
	req, _ := http.NewRequestWithContext(ctx, "GET", "http://docker/containers/json?all=1", nil)
	resp, err := dockerHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var raw []struct {
		ID     string            `json:"Id"`
		Names  []string          `json:"Names"`
		Image  string            `json:"Image"`
		State  string            `json:"State"`
		Status string            `json:"Status"`
		Labels map[string]string `json:"Labels"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return nil, err
	}
	out := make([]Container, 0, len(raw))
	for _, c := range raw {
		name := c.ID[:12]
		if len(c.Names) > 0 {
			name = strings.TrimPrefix(c.Names[0], "/")
		}
		out = append(out, Container{ID: c.ID[:12], Name: name, Image: c.Image, State: c.State, Status: c.Status, Project: c.Labels["com.docker.compose.project"]})
	}
	return out, nil
}

func dockerSummary(ctx context.Context) (*ContainerSummary, error) {
	cs, err := dockerContainers(ctx)
	if err != nil {
		return nil, err
	}
	s := &ContainerSummary{Total: len(cs)}
	for _, c := range cs {
		if c.State == "running" {
			s.Running++
		}
	}
	return s, nil
}

func dockerAction(ctx context.Context, id, verb string) error {
	req, _ := http.NewRequestWithContext(ctx, "POST", "http://docker/containers/"+id+"/"+verb, bytes.NewReader(nil))
	resp, err := dockerHTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode != 304 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		var m struct{ Message string }
		if json.Unmarshal(b, &m) == nil && m.Message != "" {
			return errString(m.Message)
		}
		return errString(resp.Status)
	}
	return nil
}

type errString string

func (e errString) Error() string { return string(e) }
