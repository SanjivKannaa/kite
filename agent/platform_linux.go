//go:build linux

package main

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/shirou/gopsutil/v4/sensors"
)

type linuxPlatform struct {
	cfg *Config
	smi string
}

func newPlatform(cfg *Config) platform {
	p := &linuxPlatform{cfg: cfg}
	if cfg.GPU == "nvidia" { // never "auto" here: on magickite nvidia-smi wakes the dGPU
		p.smi = nvidiaSMIPath()
	}
	return p
}

func (p *linuxPlatform) extras(ctx context.Context) platformExtras {
	var ex platformExtras
	if ts, err := sensors.TemperaturesWithContext(ctx); err == nil || len(ts) > 0 {
		var cores []float64
		for _, t := range ts {
			if t.Temperature <= 0 || t.Temperature > 150 {
				continue
			}
			k := t.SensorKey
			switch {
			case strings.HasPrefix(k, "coretemp_package") || strings.HasPrefix(k, "k10temp_tctl") || strings.HasPrefix(k, "k10temp_tdie"):
				v := r1(t.Temperature)
				ex.CPUTemp = &v
				ex.Temps = append(ex.Temps, Temp{Label: "CPU package", C: v})
			case strings.HasPrefix(k, "coretemp_core"):
				cores = append(cores, t.Temperature)
			default:
				ex.Temps = append(ex.Temps, Temp{Label: prettySensor(k), C: r1(t.Temperature)})
			}
		}
		if ex.CPUTemp == nil && len(cores) > 0 {
			sort.Float64s(cores)
			v := r1(cores[len(cores)-1])
			ex.CPUTemp = &v
		}
		sort.SliceStable(ex.Temps, func(i, j int) bool { return ex.Temps[i].Label < ex.Temps[j].Label })
		seen := map[string]int{}
		for i := range ex.Temps { // "Dell", "Dell 2", "Dell 3"…
			l := ex.Temps[i].Label
			seen[l]++
			if seen[l] > 1 {
				ex.Temps[i].Label = l + " " + strconv.Itoa(seen[l])
			}
		}
		if len(ex.Temps) > 12 {
			ex.Temps = ex.Temps[:12]
		}
	}
	ex.Fans = linuxFans()
	ex.Battery = linuxBattery()
	if p.smi != "" {
		ex.GPUs = nvidiaGPUs(ctx, p.smi)
	}
	return ex
}

func prettySensor(k string) string {
	r := strings.NewReplacer("_", " ", "nvme composite", "NVMe", "acpitz", "ACPI", "iwlwifi 1", "Wi-Fi", "dell smm", "Dell", "pch ", "PCH ")
	return r.Replace(k)
}

func readTrim(p string) string { b, _ := os.ReadFile(p); return strings.TrimSpace(string(b)) }

func linuxFans() []Fan {
	var out []Fan
	files, _ := filepath.Glob("/sys/class/hwmon/hwmon*/fan*_input")
	for _, f := range files {
		v, err := strconv.ParseFloat(readTrim(f), 64)
		if err != nil {
			continue
		}
		dir := filepath.Dir(f)
		label := readTrim(strings.TrimSuffix(f, "_input") + "_label")
		if label == "" {
			label = readTrim(filepath.Join(dir, "name")) + " " + strings.TrimSuffix(filepath.Base(f), "_input")
		}
		out = append(out, Fan{Label: label, RPM: v})
	}
	return out
}

func linuxBattery() *Battery {
	dirs, _ := filepath.Glob("/sys/class/power_supply/BAT*")
	if len(dirs) == 0 {
		return nil
	}
	cap, err := strconv.ParseFloat(readTrim(filepath.Join(dirs[0], "capacity")), 64)
	if err != nil {
		return nil
	}
	st := readTrim(filepath.Join(dirs[0], "status"))
	return &Battery{Percent: cap, Status: st, Charging: st == "Charging"}
}
