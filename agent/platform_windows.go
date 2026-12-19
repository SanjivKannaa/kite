//go:build windows

package main

import (
	"context"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/shirou/gopsutil/v4/process"
	"golang.org/x/sys/windows"
)

var (
	user32                       = windows.NewLazySystemDLL("user32.dll")
	procGetForegroundWindow      = user32.NewProc("GetForegroundWindow")
	procGetWindowTextW           = user32.NewProc("GetWindowTextW")
	procGetWindowThreadProcessId = user32.NewProc("GetWindowThreadProcessId")

	pdh                              = windows.NewLazySystemDLL("pdh.dll")
	procPdhOpenQueryW                = pdh.NewProc("PdhOpenQueryW")
	procPdhAddEnglishCounterW        = pdh.NewProc("PdhAddEnglishCounterW")
	procPdhCollectQueryData          = pdh.NewProc("PdhCollectQueryData")
	procPdhGetFormattedCounterArrayW = pdh.NewProc("PdhGetFormattedCounterArrayW")
	procPdhCloseQuery                = pdh.NewProc("PdhCloseQuery")
)

const (
	pdhFmtDouble  = 0x00000200
	pdhFmtNoCap   = 0x00008000
	pdhMoreData   = 0x800007D2
	pdhCstatValid = 0x00000000
	pdhCstatNew   = 0x00000001
)

type winPlatform struct {
	cfg *Config
	smi string

	gpuQ *pdhQuery

	lhmMu   sync.Mutex
	lhm     *lhmData
	lhmTime time.Time
}

func newPlatform(cfg *Config) platform {
	p := &winPlatform{cfg: cfg}
	if cfg.GPU == "auto" || cfg.GPU == "nvidia" {
		p.smi = nvidiaSMIPath()
	}
	if cfg.GPU != "none" {
		p.gpuQ = newPDHQuery(`\GPU Engine(*)\Utilization Percentage`, `\GPU Adapter Memory(*)\Dedicated Usage`)
	}
	return p
}

func (p *winPlatform) extras(ctx context.Context) platformExtras {
	var ex platformExtras
	ex.Foreground = foreground()

	// Windows counters: per-process GPU use (finds the game) and a vendor-neutral GPU load / VRAM.
	var pdhUtil, pdhVRAM float64
	havePDH := false
	if p.gpuQ != nil {
		if vals, ok := p.gpuQ.collect(); ok {
			havePDH = true
			byPID := map[int32]float64{}
			byLUID := map[string]float64{}
			for _, v := range vals[0] {
				// pid_1234_luid_0x00000000_0x0000C3A1_phys_0_eng_0_engtype_3D
				pid, luid, eng := parseEngine(v.name)
				if eng != "3d" && eng != "graphics_1" && eng != "compute_0" && eng != "compute_1" {
					continue
				}
				byPID[pid] += v.value
				byLUID[luid] += v.value
			}
			for _, u := range byLUID {
				pdhUtil = max(pdhUtil, u)
			}
			for _, v := range vals[1] {
				pdhVRAM = max(pdhVRAM, v.value)
			}
			var best int32
			bestV := 0.0
			for pid, u := range byPID {
				if pid > 4 && u > bestV {
					best, bestV = pid, u
				}
			}
			if bestV >= 1 {
				name := ""
				if pr, err := process.NewProcessWithContext(ctx, best); err == nil {
					name, _ = pr.NameWithContext(ctx)
				}
				ex.GPUProc = &Proc{PID: best, Name: name, GPU: r1(min(bestV, 100))}
			}
		}
	}

	if p.smi != "" {
		ex.GPUs = nvidiaGPUs(ctx, p.smi)
	}
	if len(ex.GPUs) == 0 && havePDH {
		ex.GPUs = []GPU{{Name: gpuName(), Util: r1(min(pdhUtil, 100)), MemUsedMB: r1(pdhVRAM / (1 << 20)), Source: "windows"}}
	}

	if p.cfg.LHMURL != "" {
		if d := p.lhmCached(ctx); d != nil {
			ex.CPUTemp, ex.Temps, ex.Fans = d.CPUTemp, d.Temps, d.Fans
			if len(ex.GPUs) > 0 && ex.GPUs[0].TempC == nil {
				ex.GPUs[0].TempC = d.GPUTemp
			}
		}
	}
	return ex
}

// LibreHardwareMonitor is polled at most every 4 s; if it isn't running we back off for a minute.
func (p *winPlatform) lhmCached(ctx context.Context) *lhmData {
	p.lhmMu.Lock()
	defer p.lhmMu.Unlock()
	if time.Since(p.lhmTime) < 4*time.Second || (p.lhm == nil && time.Since(p.lhmTime) < time.Minute) {
		return p.lhm
	}
	p.lhm = lhmRead(ctx, p.cfg.LHMURL)
	p.lhmTime = time.Now()
	return p.lhm
}

var engRe = regexp.MustCompile(`pid_(\d+)_luid_(0x[0-9A-Fa-f]+_0x[0-9A-Fa-f]+).*engtype_(\w+)`)

func parseEngine(s string) (int32, string, string) {
	m := engRe.FindStringSubmatch(s)
	if m == nil {
		return 0, "", ""
	}
	pid, _ := strconv.Atoi(m[1])
	return int32(pid), m[2], strings.ToLower(m[3])
}

var gpuNameOnce sync.Once
var gpuNameVal = "GPU"

func gpuName() string {
	gpuNameOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		out, err := command(ctx, "powershell", "-NoProfile", "-Command",
			"(Get-CimInstance Win32_VideoController | Sort-Object AdapterRAM -Descending | Select-Object -First 1).Name").Output()
		if err == nil && strings.TrimSpace(string(out)) != "" {
			gpuNameVal = strings.TrimSpace(string(out))
		}
	})
	return gpuNameVal
}

func foreground() *Proc {
	hwnd, _, _ := procGetForegroundWindow.Call()
	if hwnd == 0 {
		return nil
	}
	var pid uint32
	procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	buf := make([]uint16, 256)
	n, _, _ := procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	pr := &Proc{PID: int32(pid), Title: syscall.UTF16ToString(buf[:n])}
	if p, err := process.NewProcess(int32(pid)); err == nil {
		pr.Name, _ = p.Name()
	}
	return pr
}

// ---- minimal PDH (performance counters) wrapper ----

type pdhValue struct {
	name  string
	value float64
}

type pdhQuery struct {
	paths    []string
	q        uintptr
	counters []uintptr
	made     time.Time
	primed   bool
}

func newPDHQuery(paths ...string) *pdhQuery { return &pdhQuery{paths: paths} }

func (p *pdhQuery) open() bool {
	if p.q != 0 {
		procPdhCloseQuery.Call(p.q)
		p.q, p.counters, p.primed = 0, nil, false
	}
	if procPdhOpenQueryW.Find() != nil {
		return false
	}
	if r, _, _ := procPdhOpenQueryW.Call(0, 0, uintptr(unsafe.Pointer(&p.q))); r != 0 {
		return false
	}
	for _, path := range p.paths {
		var c uintptr
		ptr, _ := syscall.UTF16PtrFromString(path)
		if r, _, _ := procPdhAddEnglishCounterW.Call(p.q, uintptr(unsafe.Pointer(ptr)), 0, uintptr(unsafe.Pointer(&c))); r != 0 {
			c = 0
		}
		p.counters = append(p.counters, c)
	}
	p.made = time.Now()
	return true
}

// collect returns one value list per path. Wildcard instances (processes) come and go, so the query is rebuilt every 30 s.
func (p *pdhQuery) collect() ([][]pdhValue, bool) {
	if p.q == 0 || time.Since(p.made) > 30*time.Second {
		if !p.open() {
			return nil, false
		}
	}
	if r, _, _ := procPdhCollectQueryData.Call(p.q); r != 0 {
		return nil, false
	}
	if !p.primed { // rate counters need two collections
		p.primed = true
		time.Sleep(200 * time.Millisecond)
		procPdhCollectQueryData.Call(p.q)
	}
	out := make([][]pdhValue, len(p.counters))
	for i, c := range p.counters {
		if c != 0 {
			out[i] = pdhArray(c)
		}
	}
	return out, true
}

// PDH_FMT_COUNTERVALUE_ITEM_W on 64-bit: name pointer (8), CStatus (4) + padding (4), double (8)
type pdhItem struct {
	name    *uint16
	cstatus uint32
	_       uint32
	value   float64
}

func pdhArray(c uintptr) []pdhValue {
	var size, count uint32
	r, _, _ := procPdhGetFormattedCounterArrayW.Call(c, pdhFmtDouble|pdhFmtNoCap, uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&count)), 0)
	if uint32(r) != pdhMoreData || size == 0 {
		return nil
	}
	buf := make([]byte, size)
	r, _, _ = procPdhGetFormattedCounterArrayW.Call(c, pdhFmtDouble|pdhFmtNoCap, uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&count)), uintptr(unsafe.Pointer(&buf[0])))
	if r != 0 {
		return nil
	}
	items := unsafe.Slice((*pdhItem)(unsafe.Pointer(&buf[0])), count)
	out := make([]pdhValue, 0, count)
	for _, it := range items {
		if it.cstatus != pdhCstatValid && it.cstatus != pdhCstatNew {
			continue
		}
		out = append(out, pdhValue{name: windows.UTF16PtrToString(it.name), value: it.value})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].value > out[j].value })
	return out
}
