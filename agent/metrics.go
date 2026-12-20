package main

import (
	"context"
	"log"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/shirou/gopsutil/v4/mem"
	"github.com/shirou/gopsutil/v4/net"
	"github.com/shirou/gopsutil/v4/process"
)

const sampleEvery = 2 * time.Second
const historyLen = 900 // 30 minutes at 2 s

type HostInfo struct {
	Hostname string `json:"hostname"`
	OS       string `json:"os"`
	Platform string `json:"platform"`
	Kernel   string `json:"kernel"`
	Uptime   uint64 `json:"uptime"`
}

type CPUInfo struct {
	Model   string    `json:"model"`
	Cores   int       `json:"cores"`
	Threads int       `json:"threads"`
	Percent float64   `json:"percent"`
	PerCore []float64 `json:"perCore"`
	MHz     float64   `json:"mhz,omitempty"`
	TempC   *float64  `json:"tempC,omitempty"`
}

type MemInfo struct {
	Total     uint64  `json:"total"`
	Used      uint64  `json:"used"`
	Percent   float64 `json:"percent"`
	SwapTotal uint64  `json:"swapTotal"`
	SwapUsed  uint64  `json:"swapUsed"`
}

type Disk struct {
	Mount   string  `json:"mount"`
	FS      string  `json:"fs"`
	Total   uint64  `json:"total"`
	Used    uint64  `json:"used"`
	Percent float64 `json:"percent"`
}

type Rate struct {
	In  float64 `json:"in"`  // bytes/s received or read
	Out float64 `json:"out"` // bytes/s sent or written
}

type Temp struct {
	Label string  `json:"label"`
	C     float64 `json:"c"`
}

type Fan struct {
	Label string  `json:"label"`
	RPM   float64 `json:"rpm"`
}

type GPU struct {
	Name        string   `json:"name"`
	Util        float64  `json:"util"`
	MemUsedMB   float64  `json:"memUsedMB"`
	MemTotalMB  float64  `json:"memTotalMB,omitempty"`
	TempC       *float64 `json:"tempC,omitempty"`
	PowerW      *float64 `json:"powerW,omitempty"`
	PowerLimitW *float64 `json:"powerLimitW,omitempty"`
	ClockMHz    *float64 `json:"clockMHz,omitempty"`
	MemClockMHz *float64 `json:"memClockMHz,omitempty"`
	FanPct      *float64 `json:"fanPct,omitempty"`
	Source      string   `json:"source"`
}

type Battery struct {
	Percent  float64 `json:"percent"`
	Status   string  `json:"status"`
	Charging bool    `json:"charging"`
}

type Proc struct {
	PID   int32   `json:"pid"`
	Name  string  `json:"name"`
	Title string  `json:"title,omitempty"`
	CPU   float64 `json:"cpu"`
	MemMB float64 `json:"memMB"`
	GPU   float64 `json:"gpu,omitempty"`
}

type ContainerSummary struct {
	Running int `json:"running"`
	Total   int `json:"total"`
}

type Snapshot struct {
	Time       int64             `json:"time"`
	Host       HostInfo          `json:"host"`
	CPU        CPUInfo           `json:"cpu"`
	Load       []float64         `json:"load,omitempty"`
	Mem        MemInfo           `json:"mem"`
	Disks      []Disk            `json:"disks"`
	DiskIO     Rate              `json:"diskIO"`
	Net        Rate              `json:"net"`
	Temps      []Temp            `json:"temps,omitempty"`
	Fans       []Fan             `json:"fans,omitempty"`
	GPUs       []GPU             `json:"gpus,omitempty"`
	Battery    *Battery          `json:"battery,omitempty"`
	Foreground *Proc             `json:"foreground,omitempty"`
	GPUProc    *Proc             `json:"gpuProc,omitempty"`
	Containers *ContainerSummary `json:"containers,omitempty"`
}

// Sample is one history point; -1 means "not measured".
type Sample struct {
	T      int64
	CPU    float64
	Mem    float64
	GPU    float64
	VRAM   float64
	CPUT   float64
	GPUT   float64
	NetIn  float64
	NetOut float64
}

// platform hooks, implemented per OS
type platformExtras struct {
	CPUTemp    *float64
	Temps      []Temp
	Fans       []Fan
	GPUs       []GPU
	Battery    *Battery
	Foreground *Proc
	GPUProc    *Proc
}

type Sampler struct {
	cfg *Config

	mu       sync.RWMutex
	snap     Snapshot
	hist     []Sample
	procs    []Proc
	procWant time.Time

	lastNet  *net.IOCountersStat
	lastDisk map[string]disk.IOCountersStat
	lastT    time.Time
	procPrev map[int32]float64 // pid -> cpu seconds
	ctLast   *ContainerSummary
	ctTime   time.Time
	procT    time.Time

	static struct {
		model          string
		cores, threads int
	}
	plat     platform
	onSample func(Snapshot) // alert rules
}

type platform interface {
	extras(ctx context.Context) platformExtras
}

func newSampler(cfg *Config) *Sampler {
	s := &Sampler{cfg: cfg, procPrev: map[int32]float64{}}
	if infos, err := cpu.Info(); err == nil && len(infos) > 0 {
		s.static.model = strings.TrimSpace(infos[0].ModelName)
	}
	s.static.cores, _ = cpu.Counts(false)
	s.static.threads, _ = cpu.Counts(true)
	s.plat = newPlatform(cfg)
	cpu.Percent(0, true) // prime
	return s
}

func (s *Sampler) Run(ctx context.Context) {
	t := time.NewTicker(sampleEvery)
	defer t.Stop()
	s.sample(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.sample(ctx)
		}
	}
}

func r1(v float64) float64 { return math.Round(v*10) / 10 }
func r2(v float64) float64 { return math.Round(v*100) / 100 }

func (s *Sampler) sample(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 1800*time.Millisecond)
	defer cancel()
	now := time.Now()
	snap := Snapshot{Time: now.UnixMilli()}

	if hi, err := host.InfoWithContext(ctx); err == nil {
		snap.Host = HostInfo{Hostname: hi.Hostname, OS: hi.OS, Platform: strings.TrimSpace(hi.Platform + " " + hi.PlatformVersion), Kernel: hi.KernelVersion, Uptime: hi.Uptime}
	}
	snap.CPU = CPUInfo{Model: s.static.model, Cores: s.static.cores, Threads: s.static.threads}
	if per, err := cpu.PercentWithContext(ctx, 0, true); err == nil && len(per) > 0 {
		sum := 0.0
		for i := range per {
			per[i] = r1(per[i])
			sum += per[i]
		}
		snap.CPU.PerCore = per
		snap.CPU.Percent = r1(sum / float64(len(per)))
	}
	if infos, err := cpu.InfoWithContext(ctx); err == nil && len(infos) > 0 {
		snap.CPU.MHz = infos[0].Mhz
	}
	if l, err := load.AvgWithContext(ctx); err == nil && (l.Load1+l.Load5+l.Load15) > 0 {
		snap.Load = []float64{r2(l.Load1), r2(l.Load5), r2(l.Load15)}
	}
	if vm, err := mem.VirtualMemoryWithContext(ctx); err == nil {
		used := vm.Total - vm.Available
		snap.Mem = MemInfo{Total: vm.Total, Used: used, Percent: r1(float64(used) / float64(vm.Total) * 100)}
	}
	if sw, err := mem.SwapMemoryWithContext(ctx); err == nil {
		snap.Mem.SwapTotal, snap.Mem.SwapUsed = sw.Total, sw.Used
	}
	snap.Disks = disks(ctx)

	dt := now.Sub(s.lastT).Seconds()
	if nc, err := net.IOCountersWithContext(ctx, true); err == nil {
		var tot net.IOCountersStat
		for _, n := range nc {
			if skipNIC(n.Name) {
				continue
			}
			tot.BytesRecv += n.BytesRecv
			tot.BytesSent += n.BytesSent
		}
		if s.lastNet != nil && dt > 0 && tot.BytesRecv >= s.lastNet.BytesRecv && tot.BytesSent >= s.lastNet.BytesSent {
			snap.Net = Rate{In: math.Round(float64(tot.BytesRecv-s.lastNet.BytesRecv) / dt), Out: math.Round(float64(tot.BytesSent-s.lastNet.BytesSent) / dt)}
		}
		s.lastNet = &tot
	}
	if dc, err := disk.IOCountersWithContext(ctx); err == nil {
		if s.lastDisk != nil && dt > 0 {
			var rd, wr uint64
			for k, d := range dc {
				if p, ok := s.lastDisk[k]; ok && d.ReadBytes >= p.ReadBytes && d.WriteBytes >= p.WriteBytes {
					rd += d.ReadBytes - p.ReadBytes
					wr += d.WriteBytes - p.WriteBytes
				}
			}
			snap.DiskIO = Rate{In: math.Round(float64(rd) / dt), Out: math.Round(float64(wr) / dt)}
		}
		s.lastDisk = dc
	}
	s.lastT = now

	ex := s.plat.extras(ctx)
	snap.CPU.TempC = ex.CPUTemp
	snap.Temps, snap.Fans, snap.GPUs, snap.Battery = ex.Temps, ex.Fans, ex.GPUs, ex.Battery
	snap.Foreground, snap.GPUProc = ex.Foreground, ex.GPUProc

	if s.cfg.Docker {
		if time.Since(s.ctTime) > 10*time.Second {
			s.ctTime = now
			if cs, err := dockerSummary(ctx); err == nil {
				s.ctLast = cs
			}
		}
		snap.Containers = s.ctLast
	}

	h := Sample{T: snap.Time, CPU: snap.CPU.Percent, Mem: snap.Mem.Percent, GPU: -1, VRAM: -1, CPUT: -1, GPUT: -1, NetIn: snap.Net.In, NetOut: snap.Net.Out}
	if snap.CPU.TempC != nil {
		h.CPUT = *snap.CPU.TempC
	}
	if len(snap.GPUs) > 0 {
		g := snap.GPUs[0]
		h.GPU = g.Util
		if g.MemTotalMB > 0 {
			h.VRAM = r1(g.MemUsedMB / g.MemTotalMB * 100)
		}
		if g.TempC != nil {
			h.GPUT = *g.TempC
		}
	}

	var procs []Proc
	s.mu.RLock()
	want := time.Since(s.procWant) < time.Minute
	s.mu.RUnlock()
	if want {
		procs = s.topProcs(ctx)
	}

	s.mu.Lock()
	s.snap = snap
	s.hist = append(s.hist, h)
	if len(s.hist) > historyLen {
		s.hist = s.hist[len(s.hist)-historyLen:]
	}
	if want {
		s.procs = procs
	}
	s.mu.Unlock()
	if s.onSample != nil {
		s.onSample(snap)
	}
}

func skipNIC(name string) bool {
	n := strings.ToLower(name)
	for _, p := range []string{"lo", "docker", "br-", "veth", "virbr", "tailscale", "loopback", "vethernet", "isatap", "teredo"} {
		if strings.HasPrefix(n, p) {
			return true
		}
	}
	return false
}

func disks(ctx context.Context) []Disk {
	parts, err := disk.PartitionsWithContext(ctx, false)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	out := []Disk{}
	for _, p := range parts {
		if seen[p.Device] || strings.HasPrefix(p.Mountpoint, "/snap") || strings.HasPrefix(p.Mountpoint, "/boot") ||
			strings.HasPrefix(p.Mountpoint, "/var/lib/docker") || p.Fstype == "squashfs" || p.Fstype == "overlay" {
			continue
		}
		u, err := disk.UsageWithContext(ctx, p.Mountpoint)
		if err != nil || u.Total < 1<<30 {
			continue
		}
		seen[p.Device] = true
		out = append(out, Disk{Mount: p.Mountpoint, FS: p.Fstype, Total: u.Total, Used: u.Used, Percent: r1(u.UsedPercent)})
	}
	return out
}

// topProcs returns the 25 busiest processes. CPU % is of the whole machine, like Task Manager.
func (s *Sampler) topProcs(ctx context.Context) []Proc {
	ps, err := process.ProcessesWithContext(ctx)
	if err != nil {
		return nil
	}
	now := time.Now()
	dt := now.Sub(s.procT).Seconds()
	threads := float64(max(s.static.threads, 1))
	cur := make(map[int32]float64, len(ps))
	out := make([]Proc, 0, len(ps))
	for _, p := range ps {
		t, err := p.TimesWithContext(ctx)
		if err != nil {
			continue
		}
		secs := t.User + t.System
		cur[p.Pid] = secs
		name, _ := p.NameWithContext(ctx)
		pr := Proc{PID: p.Pid, Name: name}
		if prev, ok := s.procPrev[p.Pid]; ok && dt > 0 && secs >= prev {
			pr.CPU = r1((secs - prev) / dt / threads * 100)
		}
		if mi, err := p.MemoryInfoWithContext(ctx); err == nil {
			pr.MemMB = r1(float64(mi.RSS) / (1 << 20))
		}
		out = append(out, pr)
	}
	s.procPrev, s.procT = cur, now
	sort.Slice(out, func(i, j int) bool {
		if out[i].CPU != out[j].CPU {
			return out[i].CPU > out[j].CPU
		}
		return out[i].MemMB > out[j].MemMB
	})
	if len(out) > 25 {
		out = out[:25]
	}
	return out
}

func (s *Sampler) Snapshot() Snapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.snap
}

func (s *Sampler) Processes() []Proc {
	s.mu.Lock()
	first := time.Since(s.procWant) > time.Minute
	s.procWant = time.Now()
	s.mu.Unlock()
	if first { // nothing fresh yet: take two quick samples so CPU % means something
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		s.topProcs(ctx)
		time.Sleep(700 * time.Millisecond)
		p := s.topProcs(ctx)
		s.mu.Lock()
		s.procs = p
		s.mu.Unlock()
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.procs
}

// History returns column arrays of samples newer than since (unix ms).
func (s *Sampler) History(since int64) map[string]any {
	s.mu.RLock()
	defer s.mu.RUnlock()
	n := len(s.hist)
	i := sort.Search(n, func(i int) bool { return s.hist[i].T > since })
	cols := map[string][]float64{}
	ts := make([]int64, 0, n-i)
	for _, k := range []string{"cpu", "mem", "gpu", "vram", "cpuT", "gpuT", "netIn", "netOut"} {
		cols[k] = make([]float64, 0, n-i)
	}
	for _, h := range s.hist[i:] {
		ts = append(ts, h.T)
		cols["cpu"] = append(cols["cpu"], h.CPU)
		cols["mem"] = append(cols["mem"], h.Mem)
		cols["gpu"] = append(cols["gpu"], h.GPU)
		cols["vram"] = append(cols["vram"], h.VRAM)
		cols["cpuT"] = append(cols["cpuT"], h.CPUT)
		cols["gpuT"] = append(cols["gpuT"], h.GPUT)
		cols["netIn"] = append(cols["netIn"], h.NetIn)
		cols["netOut"] = append(cols["netOut"], h.NetOut)
	}
	out := map[string]any{"t": ts, "intervalMs": sampleEvery.Milliseconds()}
	for k, v := range cols {
		out[k] = v
	}
	return out
}

func logf(format string, a ...any) { log.Printf(format, a...) }
