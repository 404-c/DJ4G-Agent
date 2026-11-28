// power.go：模组/路由器温度与电源遥测（移植自作者 agent 的 power.go）。
// 只读 Linux sysfs；QDC507 的 qpnp-vadc 路径属于安卓内核，这里读取
// 宿主（OpenWrt）的 thermal/hwmon/power_supply，用于监控散热。
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type powerReading struct {
	Kind         string   `json:"kind"`
	Name         string   `json:"name"`
	Path         string   `json:"path"`
	VoltageV     *float64 `json:"voltage_v,omitempty"`
	CurrentA     *float64 `json:"current_a,omitempty"`
	PowerW       *float64 `json:"power_w,omitempty"`
	TemperatureC *float64 `json:"temperature_c,omitempty"`
	Capacity     *int     `json:"capacity_percent,omitempty"`
	Online       *bool    `json:"online,omitempty"`
	Status       string   `json:"status,omitempty"`
}

type powerStatus struct {
	Supported   bool           `json:"supported"`
	Readings    []powerReading `json:"readings"`
	MaxTempC    float64        `json:"max_temp_c"`
	SampledAtMS int64          `json:"sampled_at_ms"`
}

func readScaledFloat(path string, scale float64) *float64 {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(string(raw)), 64)
	if err != nil || v <= 0 {
		return nil
	}
	v /= scale
	return &v
}

func readIntFile(path string) *int {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	v, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		return nil
	}
	return &v
}

func readTextFile(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

// samplePower 采集一次遥测（thermal 区、hwmon、power_supply）。
func samplePower() powerStatus {
	out := powerStatus{Readings: make([]powerReading, 0, 8)}
	if paths, _ := filepath.Glob("/sys/class/thermal/thermal_zone*"); len(paths) > 0 {
		for _, p := range paths {
			temp := readScaledFloat(filepath.Join(p, "temp"), 1000)
			if temp == nil {
				continue
			}
			name := readTextFile(filepath.Join(p, "type"))
			if name == "" {
				name = filepath.Base(p)
			}
			if *temp > out.MaxTempC {
				out.MaxTempC = *temp
			}
			out.Readings = append(out.Readings, powerReading{
				Kind: "thermal", Name: name, Path: p, TemperatureC: temp,
			})
		}
	}
	if paths, _ := filepath.Glob("/sys/class/hwmon/hwmon*"); len(paths) > 0 {
		for _, p := range paths {
			r := powerReading{Kind: "hwmon", Name: readTextFile(filepath.Join(p, "name")), Path: p}
			if r.Name == "" {
				r.Name = filepath.Base(p)
			}
			r.VoltageV = readScaledFloat(filepath.Join(p, "in1_input"), 1000)
			r.CurrentA = readScaledFloat(filepath.Join(p, "curr1_input"), 1000)
			r.PowerW = readScaledFloat(filepath.Join(p, "power1_input"), 1_000_000)
			r.TemperatureC = readScaledFloat(filepath.Join(p, "temp1_input"), 1000)
			if r.TemperatureC != nil && *r.TemperatureC > out.MaxTempC {
				out.MaxTempC = *r.TemperatureC
			}
			if r.VoltageV != nil || r.CurrentA != nil || r.PowerW != nil || r.TemperatureC != nil {
				out.Readings = append(out.Readings, r)
			}
		}
	}
	if paths, _ := filepath.Glob("/sys/class/power_supply/*"); len(paths) > 0 {
		for _, p := range paths {
			r := powerReading{Kind: "power_supply", Name: filepath.Base(p), Path: p}
			r.VoltageV = readScaledFloat(filepath.Join(p, "voltage_now"), 1_000_000)
			r.CurrentA = readScaledFloat(filepath.Join(p, "current_now"), 1_000_000)
			r.PowerW = readScaledFloat(filepath.Join(p, "power_now"), 1_000_000)
			r.Capacity = readIntFile(filepath.Join(p, "capacity"))
			if online := readIntFile(filepath.Join(p, "online")); online != nil {
				v := *online != 0
				r.Online = &v
			}
			r.Status = readTextFile(filepath.Join(p, "status"))
			if r.VoltageV != nil || r.CurrentA != nil || r.PowerW != nil || r.Capacity != nil {
				out.Readings = append(out.Readings, r)
			}
		}
	}
	out.Supported = len(out.Readings) > 0
	out.SampledAtMS = time.Now().UnixMilli()
	return out
}

var (
	powerMu    sync.Mutex
	powerLast  powerStatus
	powerAt    time.Time
	tempWarnAt time.Time
)

// cachedPower 1 秒缓存，供 /api/status 与温度告警共用。
func cachedPower() powerStatus {
	powerMu.Lock()
	defer powerMu.Unlock()
	if time.Since(powerAt) < time.Second {
		return powerLast
	}
	powerLast, powerAt = samplePower(), time.Now()
	if powerLast.MaxTempC >= 75 && time.Since(tempWarnAt) > 5*time.Minute {
		tempWarnAt = time.Now()
		fmt.Fprintf(os.Stderr, "temperature warning: %.1f°C\n", powerLast.MaxTempC)
	}
	return powerLast
}
