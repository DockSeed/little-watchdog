// SPDX-FileCopyrightText: the little-watchdog contributors
// SPDX-License-Identifier: MIT

package tui

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/DockSeed/little-watchdog/internal/config"
)

// sysCheck is one own-host check with its limit, on or off.
type sysCheck struct {
	name, typ string
	key       string // config key of the limit; 0 = off
	def       float64
	cur       float64 // limit in the config (0 = off)
	on        bool
	limit     string
}

// sysChecks lists the four own-host checks with their limits.
func sysChecks(c *config.Config) []sysCheck {
	d := config.Defaults()
	mk := func(name, typ, key string, def, v float64, f string, a ...any) sysCheck {
		s := sysCheck{name: name, typ: typ, key: key, def: def, cur: v, on: v > 0, limit: "off"}
		if s.on {
			s.limit = fmt.Sprintf(f, a...)
		}
		return s
	}
	rows := []sysCheck{
		mk("cpu", "cpu", "CPU_MAX_PCT", d.CPUMaxPct, c.CPUMaxPct, "above %g%% (%s average)", c.CPUMaxPct, every(c.CPUWindow)),
		mk("memory", "mem", "MEM_MIN_AVAIL_PCT", d.MemMinAvail, c.MemMinAvail, "below %g%% available", c.MemMinAvail),
		mk("disk", "disk", "DISK_MIN_FREE_PCT", d.DiskMinFree, c.DiskMinFree, "below %g%% free", c.DiskMinFree),
		mk("temperature", "temp", "TEMP_MAX_C", d.TempMaxC, c.TempMaxC, "above %g C", c.TempMaxC),
	}
	if len(c.DiskPaths) == 0 { // a limit without a disk to watch checks nothing
		rows[2].on, rows[2].limit = false, "off"
	}
	return rows
}

// sysForm edits one own-host check: on or off, its limit (the CPU also has its averaging
// window). This mask is the one way to switch such a check on or off.
func (m *model) sysForm(s sysCheck) {
	c := m.snap.cfg
	d := config.Defaults()
	val := func(v, def float64) string {
		if v <= 0 {
			v = def
		}
		return fmt.Sprintf("%g", v)
	}
	var labels, hints, vals, keys []string
	switch s.typ {
	case "cpu":
		labels, hints = []string{"Percent", "Window"}, []string{"Alarm when the CPU average is above this percent.", "Average over this long, for example 15m. At least INTERVAL."}
		keys, vals = []string{"CPU_MAX_PCT", "CPU_WINDOW"}, []string{val(c.CPUMaxPct, d.CPUMaxPct), every(c.CPUWindow)}
	case "mem":
		labels, hints = []string{"Percent"}, []string{"Alarm when less than this percent of memory is available."}
		keys, vals = []string{"MEM_MIN_AVAIL_PCT"}, []string{val(c.MemMinAvail, d.MemMinAvail)}
	case "disk":
		labels, hints = []string{"Percent"}, []string{"Alarm when less than this percent is free on any watched disk."}
		keys, vals = []string{"DISK_MIN_FREE_PCT"}, []string{val(c.DiskMinFree, d.DiskMinFree)}
	default:
		labels, hints = []string{"Degrees C", "Sensor"}, []string{"Alarm when the temperature is above this.", "Optional: a temperature file under /sys. Empty = the hottest sensor."}
		keys, vals = []string{"TEMP_MAX_C", "TEMP_SENSOR"}, []string{val(c.TempMaxC, d.TempMaxC), c.TempSensor}
	}
	spec := kindSpec{
		labels: append([]string{"Check"}, labels...),
		hints:  append([]string{"on: alarm when the limit is crossed. off: the check does not run and sends no alarms. Left/Right or Space chooses."}, hints...),
		opts:   append([][]string{{"on", "off"}}, make([][]string, len(labels))...),
	}
	f := m.newForm(s.name, spec, []string{"Save", "Cancel"}, func(f *form) string {
		tmp := m.file.Clone()
		if f.vals[0] == "off" {
			tmp.Put(keys[0], "0")
			m.flow = "Edit check"
			m.commit(tmp, s.name+" is off.")
			return ""
		}
		for i, k := range keys {
			v := strings.TrimSpace(f.vals[i+1])
			if k == "TEMP_SENSOR" {
				tmp.Set(k, v) // empty = the hottest sensor
				continue
			}
			if v == "" {
				return labels[i] + ": enter a value"
			}
			if i == 0 {
				if x, err := strconv.ParseFloat(v, 64); err == nil && x <= 0 {
					return labels[0] + ": above 0, or choose Check: off"
				}
			}
			tmp.Put(k, v)
		}
		if s.typ == "disk" && len(c.DiskPaths) == 0 {
			tmp.Put("DISK_PATHS", "/") // a limit without a disk to watch checks nothing
		}
		if _, err := config.Parse(strings.NewReader(tmp.Text())); err != nil {
			return err.Error()
		}
		m.commit(tmp, s.name+" limit saved.")
		return ""
	})
	m.flow = "Edit check"
	f.vals[0] = map[bool]string{true: "on", false: "off"}[s.on]
	copy(f.vals[1:], vals)
	f.skip = func(i int) bool { return i > 0 && f.vals[0] == "off" }
}

// machineForm is Add check > This machine: built-in checks: the four own-host checks on or off, and the disks.
// The limits stay with e on the check. The probe is not needed: the daemon reads /proc itself.
func (m *model) machineForm() *form {
	c := m.snap.cfg
	if c == nil {
		m.flow, m.dk, m.lines = "Add check", dResult, []string{"Config is invalid: " + m.snap.cfgErr}
		return nil
	}
	d := config.Defaults()
	scs := sysChecks(c)
	onOff := []string{"on", "off"}
	paths := m.raw("DISK_PATHS", strings.Join(c.DiskPaths, ","))
	spec := kindSpec{
		labels: []string{"CPU", "Memory", "Disk", "Temperature", "Disk paths"},
		hints: []string{
			"Alarm when the CPU average stays above the limit. Left/Right or Space chooses; e on the check changes the limit.",
			"Alarm when too little memory is available.",
			"Alarm when too little space is free on a disk listed under Disk paths.",
			"Alarm when the machine gets too hot. Needs a temperature sensor.",
			"Mount points to watch, with commas: /,/data. Mount points only, not plain folders.",
		},
		opts: [][]string{onOff, onOff, onOff, onOff, nil},
	}
	defs := []float64{d.CPUMaxPct, d.MemMinAvail, d.DiskMinFree, d.TempMaxC}
	f := m.newForm("Built-in checks", spec, []string{"Save", "Cancel"}, func(f *form) string {
		tmp := m.file.Clone()
		var on []string
		for i, sc := range scs {
			want := f.vals[i] == "on"
			switch {
			case want && !sc.on && sc.typ != "disk":
				tmp.Put(sc.key, fmt.Sprintf("%g", defs[i]))
			case want && sc.typ == "disk" && sc.cur <= 0:
				tmp.Put(sc.key, fmt.Sprintf("%g", defs[i]))
			case !want && sc.cur > 0:
				tmp.Put(sc.key, "0")
			}
			if want {
				on = append(on, sc.name)
			}
		}
		p := strings.TrimSpace(f.vals[4])
		if f.vals[2] == "on" && p == "" {
			return "Disk paths: type a mount point, for example /, or choose Disk: off"
		}
		if p != paths {
			tmp.Put("DISK_PATHS", p)
		}
		if _, err := config.Parse(strings.NewReader(tmp.Text())); err != nil {
			return err.Error()
		}
		what := "none"
		if len(on) > 0 {
			what = strings.Join(on, ", ")
		}
		m.lines = nil
		m.afterAdd(m.commit(tmp, "Built-in checks on: "+what+"."))
		return ""
	})
	m.flow = "Add check"
	for i, sc := range scs {
		f.vals[i] = map[bool]string{true: "on", false: "off"}[sc.on]
	}
	f.vals[4] = paths
	f.note = "These checks of this machine run from the start; this adds nothing, it switches them on or off."
	f.skip = func(i int) bool { return i == 4 && f.vals[2] == "off" }
	return f
}
