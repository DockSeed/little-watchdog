// SPDX-FileCopyrightText: the little-watchdog contributors
// SPDX-License-Identifier: MIT

package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/DockSeed/little-watchdog/internal/state"
)

// fakeProc is a /proc tree with load, uptime and (if psi) pressure files.
func fakeProc(t *testing.T, psi bool) string {
	t.Helper()
	d := t.TempDir()
	put := func(name, body string) {
		p := filepath.Join(d, name)
		os.MkdirAll(filepath.Dir(p), 0o700)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put("loadavg", "0.52 0.40 0.31 1/234 5678\n")
	put("uptime", "273600.50 1000.00\n") // 3 d 4 h
	if psi {
		put("pressure/cpu", "some avg10=1.25 avg60=0.50 avg300=0.10 total=123\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=0\n")
		put("pressure/memory", "some avg10=0.00 avg60=0.00 avg300=0.00 total=0\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=0\n")
		put("pressure/io", "some avg10=4.00 avg60=2.00 avg300=1.00 total=9\nfull avg10=3.00 avg60=1.00 avg300=0.50 total=7\n")
	}
	return d
}

// footFixture is fixture with a footprint: 7 MB RAM, 24 writes in 4 h.
func footFixture(t *testing.T) string {
	t.Helper()
	cfg := fixture(t)
	var sf string
	for _, l := range strings.Split(read(t, cfg), "\n") {
		if v, ok := strings.CutPrefix(l, "STATE_FILE="); ok {
			sf = v
		}
	}
	now := time.Now()
	foot := fmt.Sprintf(`{"version":1,"footprint":{"started":%q,"at":%q,"writes":24,"rss_kb":7168,"cpu_s":1.5},`,
		now.Add(-4*time.Hour).Format(time.RFC3339), now.Format(time.RFC3339))
	os.WriteFile(sf, []byte(strings.Replace(read(t, sf), `{"version":1,`, foot, 1)), 0o600)
	return cfg
}

// checkSize asserts the frame is h rows of w cells.
func checkSize(t *testing.T, f string, w, h int) []string {
	t.Helper()
	rs := rows(f)
	if len(rs) != h {
		t.Fatalf("rows: %d\n%s", len(rs), f)
	}
	for i, r := range rs {
		if n := len([]rune(r)); n != w {
			t.Fatalf("row %d has %d cells: %q", i, n, r)
		}
	}
	return rs
}

// col is the rune at cell x of a row.
func col(row string, x int) string { return string([]rune(row)[x]) }

func TestStatusPanel130(t *testing.T) {
	r := start(t, &App{Path: footFixture(t), Size: func() (int, int) { return 130, 30 }, Proc: fakeProc(t, true)})
	r.wait("load 1/5/15 min")
	f := r.frame()
	rs := checkSize(t, f, 130, 30)
	lw, rw := splitW(130)
	if lw+rw+1 != 130 {
		t.Fatal(lw, rw)
	}
	for y := 1; y <= 26; y++ { // the separator runs down the whole area
		if col(rs[y], lw) != "│" {
			t.Fatalf("row %d: no separator at %d: %q", y, lw, rs[y])
		}
	}
	has(t, rs[1], "State", "Check", "Last result", "Since")
	has(t, rs[3], "OK", "cpu", "5% (20s avg)")
	// block 1: the check under the cursor
	has(t, f, "Type      cpu", "State     OK since", "Result    5% (20s avg)", "Checked")
	has(t, f, "Telegram  no message yet")
	// block 2: this machine, right below it, not at the bottom of the pane
	host, _ := os.Hostname()
	has(t, f, host+" right now", "load 1/5/15 min 0.52 0.40 0.31 on "+plural(runtime.NumCPU(), "CPU", "CPUs"),
		"uptime          3 d 4 h")
	lacks(t, f, "waited", "10s    60s", "1.25%") // the pressure files are there, the pane does not show them
	head, last := -1, -1
	for i, row := range rs {
		if strings.Contains(row, "│ Telegram") {
			last = i
		}
		if strings.Contains(row, host+" right now") {
			head = i
		}
	}
	if head < 0 || last < 0 || head-last > 2 {
		t.Fatalf("a gap between the blocks (%d..%d):\n%s", last, head, f)
	}
	// cursor moves change block 1, the list keeps its cursor bar
	r.send("jjjjjj") // memory, disk, temperature, 192.0.2.12, nextcloud, photos
	r.wait("Address   http://192.0.2.12:2283/")
	f = r.frame()
	has(t, f, "State     FAIL since", "after 3 tries failed in a row", "Result    dial tcp 192.0.2.12:2283:")
	lacks(t, f, "Type      cpu")
	has(t, r.raw(), "1;38;5;203;48;5;234mFAIL") // FAIL in the pane is red
	r.send("j")
	r.wait("Type      tcp")
	has(t, r.frame(), "Address   h:53")
	r.send("?")
	r.wait("never quits")
	has(t, r.frame(), "The pane on the right follows the cursor")
	r.send("\x03")
	r.finish()
}

func TestStatusPanel160(t *testing.T) {
	r := start(t, &App{Path: fixture(t), Size: func() (int, int) { return 160, 40 }, Proc: fakeProc(t, true)})
	r.wait("load 1/5/15 min")
	f := r.frame()
	rs := checkSize(t, f, 160, 40)
	lw, _ := splitW(160)
	if col(rs[10], lw) != "│" {
		t.Fatalf("%q", rs[10])
	}
	has(t, rs[1], "Last result", "Since")
	has(t, f, "Type      cpu")
	lacks(t, f, "little-wd       ", "no footprint")
	r.send("\x03")
	r.finish()
}

func TestStatusPanelErrors(t *testing.T) {
	proc := fakeProc(t, false)
	os.Remove(filepath.Join(proc, "loadavg"))
	os.WriteFile(filepath.Join(proc, "uptime"), []byte("garbage\n"), 0o600)
	r := start(t, &App{Path: fixture(t), Size: func() (int, int) { return 160, 40 }, Proc: proc})
	r.wait("load 1/5/15 min not found")
	has(t, r.frame(), "uptime          unexpected format")
	lacks(t, r.frame(), "waited", "no PSI")
	r.send("\x03")
	r.finish()
}

func TestStatusPanelLow(t *testing.T) {
	for _, h := range []int{24, 18, 14} {
		r := start(t, &App{Path: footFixture(t), Size: func() (int, int) { return 130, h }, Proc: fakeProc(t, true)})
		r.send("jjjjjj")
		r.wait("Address   http://192.0.2.12:2283/")
		f := r.frame()
		checkSize(t, f, 130, h)
		has(t, f, "connect")
		if strings.Contains(f, "right now") != strings.Contains(f, "uptime") { // the machine block goes as a whole, never half
			t.Fatalf("%d rows: half a machine block:\n%s", h, f)
		}
		if h == 24 {
			has(t, f, "right now", "load 1/5/15 min", "  disk ")
		}
		r.send("\x03")
		r.finish()
	}
}

// An idle wide Status is redrawn at most once per sysEvery although /proc changes all the time.
func TestStatusPanelIdleRedraws(t *testing.T) {
	old := sysEvery
	sysEvery = 300 * time.Millisecond
	proc := fakeProc(t, true)
	r := start(t, &App{Path: fixture(t), Size: func() (int, int) { return 130, 30 }, Proc: proc})
	r.wait("load 1/5/15 min")
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { // the load average moves every few milliseconds
		defer close(done)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
			}
			os.WriteFile(filepath.Join(proc, "loadavg"), []byte(fmt.Sprintf("%d.00 0.40 0.31 1/234 5678\n", i%90)), 0o600)
		}
	}()
	n0 := strings.Count(r.out.String(), "\x1b[H")
	time.Sleep(1500 * time.Millisecond)
	n := strings.Count(r.out.String(), "\x1b[H") - n0
	close(stop)
	<-done
	r.send("\x03")
	r.finish()
	sysEvery = old
	if n > 1500/300+1 {
		t.Fatalf("%d frames in 1.5 s with sysEvery 300ms", n)
	}
	if n == 0 {
		t.Fatal("the panel never re-read /proc")
	}
}

func TestStatusPanelASCII(t *testing.T) {
	r := start(t, &App{Path: fixture(t), Size: func() (int, int) { return 130, 30 }, Proc: fakeProc(t, true),
		Getenv: env("TERM", "linux", "LANG", "C")})
	r.wait("load 1/5/15 min")
	f := r.frame()
	rs := checkSize(t, f, 130, 30)
	lw, _ := splitW(130)
	if col(rs[5], lw) != "|" {
		t.Fatalf("%q", rs[5])
	}
	lacks(t, f, "│", "╭", "·")
	r.send("\x03")
	r.finish()
}

func TestReadSysThrottled(t *testing.T) {
	proc := fakeProc(t, true)
	m := &model{a: &App{Proc: proc}}
	t0 := time.Now()
	if s := m.readSys(t0); s.load[0] != "0.52" || s.up != 273600500*time.Millisecond {
		t.Fatalf("%+v", *s)
	}
	os.WriteFile(filepath.Join(proc, "loadavg"), []byte("9.99 9.99 9.99 1/1 1\n"), 0o600)
	if s := m.readSys(t0.Add(sysEvery - time.Millisecond)); s.load[0] != "0.52" {
		t.Fatal("re-read within sysEvery")
	}
	if s := m.readSys(t0.Add(sysEvery)); s.load[0] != "9.99" {
		t.Fatal("no re-read after sysEvery")
	}
	// a huge file is read only up to the buffer
	os.WriteFile(filepath.Join(proc, "loadavg"), []byte("1.00 2.00 3.00 "+strings.Repeat("x", 1<<20)), 0o600)
	if s := m.readSys(t0.Add(3 * sysEvery)); s.load != [3]string{"1.00", "2.00", "3.00"} || len(m.sysBuf) != 1024 {
		t.Fatalf("%+v", s.load)
	}
	for d, want := range map[time.Duration]string{12 * time.Minute: "12 min", 5*time.Hour + 12*time.Minute: "5 h 12 min", 71 * time.Hour: "2 d 23 h"} {
		if got := upText2(d); got != want {
			t.Errorf("upText2(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestFootprintInSettingsNotPanelOrMenu(t *testing.T) {
	r := start(t, &App{Path: footFixture(t), Size: func() (int, int) { return 130, 30 }, Proc: fakeProc(t, true)})
	r.wait("Type      cpu")
	f := r.frame()
	has(t, f, "uptime")
	lacks(t, f, "little-wd       ", "7 MB RAM", "writes/h")
	r.send("m")
	r.wait("Notifications")
	lacks(t, r.frame(), "7 MB RAM") // not in the menu either: Settings has it
	r.send("jj\r")
	r.wait("little-wd: 7 MB RAM")
	has(t, r.frame(), "little-wd: 7 MB RAM · ", "6.0 disk writes/h")
	r.send("\x03")
	r.finish()
}

func TestFullWidth(t *testing.T) {
	r := start(t, &App{Path: fixture(t), Size: func() (int, int) { return 200, 40 }, Proc: fakeProc(t, true)})
	r.wait("right now")
	rs := checkSize(t, r.frame(), 200, 40)
	lw, _ := splitW(200)
	if col(rs[1], lw) != "│" || col(rs[36], lw) != "│" || !strings.HasPrefix(rs[0], " little-wd") || !strings.HasSuffix(rs[0], "1 FAIL  ") {
		t.Fatalf("list and pane do not span the terminal:\n%s", r.frame())
	}
	r.send("\x03")
	r.finish()
}

// Checked never passes a saved result off as the latest check: the daemon saves an unchanged one
// only every 10 min, while it runs every round.
func TestCheckedSaysWhenTheResultIsSaved(t *testing.T) {
	now := time.Date(2026, 11, 6, 17, 54, 30, 0, time.Local)
	e := state.Entry{LastRun: time.Date(2026, 11, 6, 17, 51, 3, 0, time.Local)}
	m := &model{}
	m.snap.beat = time.Date(2026, 11, 6, 17, 54, 3, 0, time.Local)
	if got := m.checked(e, now); got != "17:51, saved result (last round 17:54)" {
		t.Fatal(got)
	}
	m.snap.beat = e.LastRun.Add(10 * time.Second) // same minute: nothing to add
	if got := m.checked(e, now); got != "17:51" {
		t.Fatal(got)
	}
}
