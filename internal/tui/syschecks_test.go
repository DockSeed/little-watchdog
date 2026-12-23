// SPDX-FileCopyrightText: the little-watchdog contributors
// SPDX-License-Identifier: MIT

package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DockSeed/little-watchdog/internal/state"
)

func sysRig(t *testing.T, cfg string) (*rig, string) {
	sf := writeState(t,
		ent{"cpu", "cpu", "OK", "5% (15m avg)", 0, time.Time{}, time.Time{}},
		ent{"mem", "memory", "FAIL", "3% available", 3, time.Time{}, time.Time{}},
		ent{"disk", "disk /", "OK", "77% free", 0, time.Time{}, time.Time{}})
	state.Beat(sf, time.Now())
	p := newCfg(t, "STATE_FILE="+sf+"\n"+cfg)
	r := start(t, &App{Path: p, Size: sized})
	r.wait("This machine")
	return r, p
}

// This machine's checks are lines of the list; one that is off stays there, with a way to turn it on.
func TestMachineChecksInTheListWithOffRow(t *testing.T) {
	r, _ := sysRig(t, "TEMP_MAX_C=0\n")
	rs := check80(t, r.frame())
	has(t, rs[2], "This machine")
	has(t, rs[3], "OK", "cpu", "5% (15m avg)")
	has(t, rs[4], "FAIL", "memory", "3% available")
	has(t, rs[5], "OK", "disk")
	has(t, rs[6], "temperature", "off")
	lacks(t, rs[6], "[")
	r.send("jjj")
	r.wait("temperature: off, not checked")
	has(t, r.frame(), "Press e to turn it on")
	r.send("\r")
	r.wait("Alarm")
	has(t, r.frame(), "off, not checked, no alarms. Press e to turn it on.")
	r.send("\x03")
	r.finish()
}

func TestMachineCheckEditCPU(t *testing.T) {
	r, p := sysRig(t, "")
	r.send("e")
	r.wait("Percent")
	has(t, r.frame(), "Check", "(•) on", "( ) off", "Percent", "90", "Window", "15m")
	r.send("\r\x7f\x7f50\r\x7f\x7f\x7f30m\r") // Check stays on; Percent, Window
	r.wait("Saved")
	got := read(t, p)
	if !strings.Contains(got, "CPU_MAX_PCT=50\n") || !strings.Contains(got, "CPU_WINDOW=30m\n") {
		t.Fatal(got)
	}
	r.send("x")
	r.wait("Last result")
	r.send("\x03")
	r.finish()
}

func TestMachineCheckRejectsBadValues(t *testing.T) {
	r, p := sysRig(t, "")
	before := read(t, p)
	r.send("e")
	r.wait("Percent")
	r.send("\r\x7f\x7f150\r\r") // 150 %
	r.wait("Error:")
	r.send("\x1b[A\x7f\x7f\x7f\x7f0\r\r") // 0 is no limit: off is chosen at Check
	r.wait("above 0, or choose Check: off")
	r.send("\x1b[A\x7f90\r\x7f\x7f\x7f10s\r") // window below INTERVAL
	r.wait("INTERVAL")
	if read(t, p) != before {
		t.Fatal("config changed")
	}
	r.send("\x1b")
	r.wait("Last result")
	r.send("\x03")
	r.finish()
}

// One way to switch a machine check on or off: the Check choice in its mask.
func TestMachineCheckOnOffInTheMask(t *testing.T) {
	r, p := sysRig(t, "")
	r.send("e \r") // Check: off, nothing else to ask
	r.wait("cpu is off.")
	if !strings.Contains(read(t, p), "CPU_MAX_PCT=0\n") {
		t.Fatal(read(t, p))
	}
	r.send("x")
	r.wait("Last result")
	has(t, check80(t, r.frame())[3], "cpu", "off")
	r.send("d") // d does not switch a machine check off: one way only
	r.wait("e turns it off")
	r.send("e \r\r\r") // Check: on again, with the limit the mask offers
	r.wait("cpu limit saved.")
	if !strings.Contains(read(t, p), "CPU_MAX_PCT=90\n") {
		t.Fatal(read(t, p))
	}
	r.send("x")
	r.wait("Last result")
	r.send("\x03")
	r.finish()
}

func TestMachineChecksLockedWithoutWriteAccess(t *testing.T) {
	skipRoot(t)
	p := newCfg(t, "TCP_B=h:1\n")
	dir := filepath.Dir(p)
	os.Chmod(dir, 0o500)
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	r := start(t, &App{Path: p, Size: sized})
	r.wait("read-only")
	r.send("e")
	r.wait("eeds group")
	lacks(t, r.frame(), "Percent")
	r.send("x")
	r.send("\x03")
	r.finish()
	// explore mode: config unreadable
	p = newCfg(t, "TCP_B=h:1\n")
	os.Chmod(p, 0)
	t.Cleanup(func() { os.Chmod(p, 0o600) })
	r = start(t, &App{Path: p, Size: sized})
	r.wait("explore mode")
	r.send("e")
	r.wait("eeds group")
	lacks(t, r.frame(), "Percent")
	r.send("x")
	r.send("\x03")
	r.finish()
}

// Add check > This machine, built-in checks: the built-in checks on or off and the disks, in one mask.
func TestAddThisMachine(t *testing.T) {
	p := aliveCfg(t, "TCP_B=h:1\n")
	r := start(t, &App{Path: p, Size: sized})
	r.wait("Last result")
	r.send("ajjjj\r") // the fifth kind
	r.wait("Disk paths")
	f := r.frame()
	has(t, f, "Status › Add check › Built-in checks", "CPU", "(•) on", "Temperature")
	r.send("\x1b[B\x1b[B\x1b[B ") // Temperature: off
	r.send("\x1b[B" + wipe + "/,/tmp\r")
	r.wait("Built-in checks on: cpu, memory, disk.")
	got := read(t, p)
	if !strings.Contains(got, "DISK_PATHS=/,/tmp\n") || !strings.Contains(got, "TEMP_MAX_C=0\n") || strings.Contains(got, "CPU_MAX_PCT") {
		t.Fatalf("%q", got) // only what changed is written
	}
	r.send("x\x03") // not the first check of a fresh start: no question
	r.finish()
}

func TestEveryIsTheShortFormTheConfigReads(t *testing.T) {
	for d, want := range map[time.Duration]string{
		10 * time.Minute: "10m", 30 * time.Minute: "30m", 90 * time.Minute: "1h30m",
		time.Hour: "1h", time.Minute: "1m", 90 * time.Second: "1m30s", 30 * time.Second: "30s",
	} {
		if got := every(d); got != want {
			t.Errorf("every(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestSystemChecksFormKeepsALongWindowSavable(t *testing.T) {
	r, p := sysRig(t, "CPU_WINDOW=1h30m\n")
	r.send("e")
	r.wait("Percent")
	has(t, r.frame(), "1h30m")
	r.send("\r\r\r") // Save without touching the window
	r.wait("Saved")
	if got := read(t, p); !strings.Contains(got, "CPU_WINDOW=1h30m\n") {
		t.Fatal(got)
	}
	r.send("x")
	r.wait("Last result")
	r.send("\x03")
	r.finish()
}

func TestDiskWithoutPathsIsOffAndTheMaskTurnsItOnWithRoot(t *testing.T) {
	r, p := sysRig(t, "DISK_PATHS=\n")
	has(t, check80(t, r.frame())[5], "disk", "off")
	r.send("jje \r\r") // Check: on, Percent, Enter
	r.wait("disk limit saved.")
	if got := read(t, p); !strings.Contains(got, "DISK_PATHS=/\n") {
		t.Fatal(got)
	}
	r.send("x")
	r.wait("Last result")
	has(t, check80(t, r.frame())[5], "disk", "77% free")
	r.send("\x03")
	r.finish()
}

// One disk path leaves DISK_PATHS through the Disk paths field of Built-in checks.
func TestRemoveOneDiskPathInTheMask(t *testing.T) {
	for _, c := range []struct{ name, before, typed, want string }{
		{"middle", "/,/data,/home", "/,/home", "DISK_PATHS=/,/home\n"},
		{"first", "/,/data,/home", "/data,/home", "DISK_PATHS=/data,/home\n"},
		{"down to one", "/,/data", "/", "DISK_PATHS=/\n"},
	} {
		p := aliveCfg(t, "TCP_B=h:1\nDISK_PATHS="+c.before+"\n")
		r := start(t, &App{Path: p, Size: sized})
		r.wait("Last result")
		r.send("ajjjj\r")
		r.wait("Disk paths")
		has(t, r.frame(), c.before)
		r.send("\x1b[B\x1b[B\x1b[B\x1b[B" + strings.Repeat("\x7f", 20) + c.typed + "\r")
		r.wait("Built-in checks on:")
		got := read(t, p)
		if !strings.Contains(got, "\n"+c.want) || strings.Count(got, "DISK_PATHS") != 1 {
			t.Errorf("%s: %q", c.name, got)
		}
		r.send("x\x03")
		r.finish()
	}
}
