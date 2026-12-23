// SPDX-FileCopyrightText: the little-watchdog contributors
// SPDX-License-Identifier: MIT

package tui

import (
	"io"
	"strings"
	"testing"
	"time"
)

// flat is a frame as one line of words, for text that wraps.
func flat(f string) string { return strings.Join(strings.Fields(f), " ") }

// split cuts a row at the separator after the list, lw cells in.
func split(row string, lw int) (left, right string) {
	c := []rune(row)
	return string(c[:lw]), string(c[lw+1:])
}

// alive fails the test if the program has ended: Esc must never be what ends it.
func (r *rig) alive() {
	r.t.Helper()
	time.Sleep(60 * time.Millisecond)
	select {
	case err := <-r.done:
		r.t.Fatalf("the program ended (%v):\n%s", err, r.frame())
	default:
	}
}

// Two columns from twoColMin on, one column below it; nothing wider than the terminal, nothing over the other side.
func TestLayoutBySize(t *testing.T) {
	for _, c := range []struct {
		w, h int
		two  bool
	}{{80, 24, false}, {99, 30, false}, {100, 30, true}, {120, 30, true}, {200, 50, true}} {
		r := start(t, &App{Path: fixture(t), Size: func() (int, int) { return c.w, c.h }, Proc: fakeProc(t)})
		r.wait("Last result")
		rs := checkSize(t, r.frame(), c.w, c.h)
		lw, _ := splitW(c.w)
		if !c.two {
			lacks(t, r.frame(), "│", "Type      cpu")
			r.send("\r") // narrow: Enter shows the check in full, over the whole area
			r.wait("Type      cpu")
			checkSize(t, r.frame(), c.w, c.h)
			lacks(t, r.frame(), "Last result", "Hosts")
			r.send("\x1b")
			r.wait("Last result")
			r.send("\x03")
			r.finish()
			continue
		}
		r.wait("Type      cpu") // the pane shows the check under the cursor, no Enter needed
		for y := 1; y <= c.h-4; y++ {
			if col(rs[y], lw) != "│" {
				t.Fatalf("%dx%d row %d: no separator at %d: %q", c.w, c.h, y, lw, rs[y])
			}
		}
		l, rr := split(rs[1], lw)
		has(t, l, "State", "Last result")
		lacks(t, rr, "Last result")
		for _, row := range rs[2 : c.h-4] {
			l, rr := split(row, lw)
			if strings.Contains(l, "Type  ") || strings.Contains(rr, "192.0.2.12") {
				t.Fatalf("%dx%d: the sides overlap: %q", c.w, c.h, row)
			}
		}
		has(t, r.frame(), "right now") // under the details: this machine
		r.send("\r")                   // wide: Enter changes nothing, the pane follows the cursor
		r.alive()
		has(t, r.frame(), "Type      cpu")
		r.send("\x03")
		r.finish()
	}
}

// The pane belongs to the line under the cursor: a check, a host, a machine check.
func TestPaneFollowsCursor(t *testing.T) {
	r := start(t, &App{Path: fixture(t), Size: func() (int, int) { return 120, 30 }, Proc: fakeProc(t)})
	r.wait("Type      cpu")
	r.send("jjjj") // memory, disk, temperature, the host line
	r.wait("│ 192.0.2.12")
	lw, _ := splitW(120)
	var pane []string
	for _, row := range rows(r.frame())[1:26] {
		_, right := split(row, lw)
		pane = append(pane, right)
	}
	has(t, strings.Join(pane, "\n"), "192.0.2.12", "2 checks, 1 FAIL", "nextcloud", "photos") // the host: its checks and how each stands
	r.send("j")
	r.wait("Address   http://192.0.2.12:80/")
	r.send("j")
	r.wait("Address   http://192.0.2.12:2283/")
	has(t, r.frame(), "State     FAIL since")
	r.send("kkkkkkk")
	r.wait("Type      cpu")
	r.send("jjj")
	r.wait("Type      temp")
	has(t, r.frame(), "Alarm     above 85 C") // the limit of a machine check is part of its details
	r.send("\x03")
	r.finish()
}

// Esc is back or close, in every view, and never ends the program; q asks first.
func TestEscNeverQuits(t *testing.T) {
	for _, w := range []int{80, 120} {
		r := start(t, &App{Path: fixture(t), Size: func() (int, int) { return w, 30 }, Proc: fakeProc(t)})
		r.wait("Last result")
		for _, keys := range []string{
			"\x1b",          // the list
			"?\x1b",         // help
			"m\x1b",         // menu
			"a\x1b",         // the kinds
			"a\r\x1b",       // a mask
			"mjj\r\x1b\x1b", // Settings, then the menu
			"jjjjjjd\x1b",   // the question before a remove
			"mjjj\r\x1b",    // Quit in the menu asks
			"\r\x1b",        // narrow: details
			"q\x1b",         // the question before quitting
			"\x1b\x1b\x1b",  // again and again
		} {
			r.send(keys)
			r.alive()
		}
		r.send("q")
		r.wait("Quit little-wd?")
		if w >= twoColMin {
			has(t, r.frame(), "Last result") // the question stands beside the list, not over it
		}
		r.send("\x1b")
		r.waitNot("Quit little-wd?")
		r.send("q\r")
		r.finish()
	}
}

// Masks open beside the list, not over an empty frame; narrow, they take the whole view. Fields stop at a fixed width.
func TestMaskBesideList(t *testing.T) {
	for _, sz := range [][2]int{{120, 30}, {200, 50}} {
		r := start(t, &App{Path: fixture(t), Size: func() (int, int) { return sz[0], sz[1] }, Proc: fakeProc(t)})
		r.wait("Last result")
		lw, _ := splitW(sz[0])
		for _, c := range []struct{ keys, want string }{
			{"a", "What do you want to watch?"},
			{"\r", "Up check  "}, // the Host mask
			{"\x1b" + "m", "Notifications"},
			{"jj\r", "Check every"}, // Settings
			{"\x1b" + "jjjjjjd", "Remove photos?"},
		} {
			r.send(c.keys)
			r.wait(c.want)
			rs := checkSize(t, r.frame(), sz[0], sz[1])
			for _, row := range rs[1 : sz[1]-3] {
				if col(row, lw) != "│" {
					t.Fatalf("%q: separator gone: %q", c.keys, row)
				}
			}
			l, _ := split(rs[3], lw)
			has(t, l, "cpu") // the list stays where it was
			lacks(t, r.frame(), "╭", "╰")
			for _, row := range rs {
				if strings.Count(row, "_") > maxField {
					t.Fatalf("a field wider than %d: %q", maxField, row)
				}
			}
			if c.want == "Check every" {
				r.send("\x1b")
			}
		}
		r.send("\x1b\x03")
		r.finish()
	}
	r := start(t, &App{Path: fixture(t), Size: sized})
	r.wait("Last result")
	r.send("a")
	r.wait("What do you want to watch?")
	lacks(t, r.frame(), "Last result", "192.0.2.12") // narrow: the mask is the view, nothing behind it
	r.send("\x03")
	r.finish()
}

// Edit: a name that spells the old port is shown before Save, and the rename is a choice, not a surprise.
func TestEditNameFollowsTheTarget(t *testing.T) {
	_, p1 := listener(t)
	_, p2 := listener(t)
	for _, rename := range []bool{false, true} {
		sf := writeState(t, ent{"tcp", "local", "OK", "port open", 0, time.Time{}, time.Time{}})
		cfg := "STATE_FILE=" + sf + "\nTCP_LOCAL=127.0.0.1:" + p1 + ` name="Local ` + p1 + `"` + "\n"
		p := newCfg(t, cfg)
		r := start(t, &App{Path: p, Size: sized})
		r.wait("Local " + p1) // the name from the config, not the one the state file still holds
		r.send("jjjje")
		r.wait("nothing changes until Save")
		r.send("\x1b[A" + strings.Repeat("\x7f", len(p1)) + p2 + "\r\r") // Ports, then Name, then Enter checks
		r.wait("is out of date")
		has(t, flat(r.frame()), `Rename and save uses "Local `+p2+`"`, "[ Save ] [ Rename and save ]", "the history of")
		lacks(t, r.frame(), "already watched") // an edit is no double of the check it replaces
		if read(t, p) != cfg {
			t.Fatal("written before Save")
		}
		if rename {
			r.send("\x1b[C\r") // Rename and save
			r.wait("Changed Local " + p2)
			want := `TCP_LOCAL_` + p2 + "=127.0.0.1:" + p2 + ` name="Local ` + p2 + `"` + "\n"
			if got := read(t, p); !strings.HasSuffix(got, want) || strings.Contains(got, "TCP_LOCAL=") {
				t.Fatalf("%q", got)
			}
		} else {
			r.send("\r") // Save: the name stays, the history stays, nothing is renamed behind the user's back
			r.wait("Changed Local " + p1)
			want := "TCP_LOCAL=127.0.0.1:" + p2 + ` name="Local ` + p1 + `"` + "\n"
			if got := read(t, p); !strings.HasSuffix(got, want) {
				t.Fatalf("%q", got)
			}
		}
		r.send("\x03")
		r.finish()
	}
	// the name and target rules on their own
	for _, c := range []struct{ name, from, to, want string }{
		{"Local 3030", "127.0.0.1:3030", "127.0.0.1:22", "Local 22"},
		{"127.0.0.1:3030", "127.0.0.1:3030", "127.0.0.1:22", "127.0.0.1:22"},
		{"nas.lan", "nas.lan", "nas2.lan", "nas2.lan"},
		{"Router 192.168.1.1", "192.168.1.1", "192.168.1.2", "Router 192.168.1.2"},
		{"NAS ssh", "nas.lan:22", "nas.lan:2222", ""},          // the name does not spell the port
		{"Port 2201 backup", "h:22", "h:23", ""},               // 22 is no word of the name
		{"web", "http://a.lan/", "http://b.lan/", ""},          //
		{"Local 3030", "127.0.0.1:3030", "127.0.0.1:3030", ""}, // nothing changed
	} {
		if got := renameTo(c.name, c.from, c.to); got != c.want {
			t.Errorf("renameTo(%q, %q, %q) = %q, want %q", c.name, c.from, c.to, got, c.want)
		}
	}
}

// Add: a target that is watched already is said before Save, and the focus is on Back.
func TestAddingAnExistingTargetWarns(t *testing.T) {
	addr, _ := listener(t)
	p := aliveCfg(t, "TCP_NAS_SSH="+addr+` name="NAS ssh"`+"\n")
	orig := read(t, p)
	r := start(t, &App{Path: p, Size: sized})
	openAdd(r, kTCP)
	r.send(addr + "\r\r\r")
	r.wait("is already watched")
	has(t, flat(r.frame()), addr+` is already watched as "NAS ssh".`, "Save adds another.")
	r.send("\r") // the focus is on Back
	r.wait("Ports")
	if read(t, p) != orig {
		t.Fatal("saved a double without asking")
	}
	r.send("\r\r\r")
	r.wait("is already watched")
	r.send("\x1b[D\r") // Left to Save, Enter
	r.wait("Added")
	if got := read(t, p); strings.Count(got, "TCP_") != 2 {
		t.Fatalf("%q", got)
	}
	r.send("\x03")
	r.finish()
	// the name and target rules on their own
	for _, c := range []struct {
		typ, a, b string
		want      bool
	}{
		{"tcp", "NAS.lan:22", "nas.lan:22", true},
		{"tcp", "nas.lan:22", "nas.lan:23", false},
		{"http", "http://NAS.lan/x/", "http://nas.lan/x", true},
		{"http", "http://nas.lan/x", "https://nas.lan/x", false},
		{"http", "http://nas.lan/x?a=1", "http://nas.lan/x", false},
	} {
		if got := sameTarget(c.typ, c.a, c.b); got != c.want {
			t.Errorf("sameTarget(%q, %q, %q) = %v", c.typ, c.a, c.b, got)
		}
	}
}

// A very long name is cut in the list; every row keeps the terminal width, the value and the time stay.
func TestLongNameKeepsTheLayout(t *testing.T) {
	long := strings.Repeat("N", 150)
	sf := writeState(t,
		ent{"tcp", strings.ToLower(long), "OK", "port open, 0 ms", 0, time.Time{}, time.Time{}},
		ent{"tcp", "short", "OK", "port open, 1 ms", 0, time.Time{}, time.Time{}})
	for _, sz := range [][2]int{{80, 24}, {120, 30}, {40, 20}, {200, 40}} {
		w, h := sz[0], sz[1]
		m := headless(t, newCfg(t, "STATE_FILE="+sf+"\nTCP_"+long+"=h:1 name=\""+long+"\"\nTCP_SHORT=h:2 name=\"short\"\n"))
		m.a.Size = func() (int, int) { return w, h }
		var b strings.Builder
		m.render(&b)
		rs := rows(sgrRe.ReplaceAllString(strings.TrimPrefix(b.String(), "\x1b[H"), ""))
		if len(rs) != h {
			t.Fatalf("%dx%d: %d rows", w, h, len(rs))
		}
		for i, r := range rs {
			if n := len([]rune(r)); n != w {
				t.Errorf("%dx%d row %d has %d cells: %q", w, h, i, n, r)
			}
		}
		f := strings.Join(rs, "\n")
		if strings.Contains(f, long) {
			t.Errorf("%dx%d: name not cut", w, h)
		}
		if w >= 80 && (!strings.Contains(f, "port open, 0 ms") || !strings.Contains(f, "short")) {
			t.Errorf("%dx%d: value or short row lost:\n%s", w, h, f)
		}
	}
}

// fieldView keeps its cuts inside the field for every width, caret and focus.
func TestFieldViewTinyWidths(t *testing.T) {
	for _, v := range []string{"", "a", "abcdef"} {
		for fw := 1; fw <= 8; fw++ {
			for pos := -1; pos <= len(v)+1; pos++ {
				fieldView(v, fw, pos, true)
				fieldView(v, fw, pos, false)
			}
			fieldView(v, fw, atEnd, true)
		}
	}
}

// Every view survives a terminal of 0..25 columns and 0..5 rows.
func TestTinyTerminalsDoNotPanic(t *testing.T) {
	long := "http://example.com/a/very/long/path/with/many/parts"
	_, port := listener(t)
	menu := []string{}
	for k := 0; k < 9; k++ {
		menu = append(menu, "m"+strings.Repeat("j", k)+"\r")
	}
	scenes := append([]string{
		"", "\r", "?", "m", "a", "e", "d", "j", "\r\x1b",
		"a\r", "aj\r", "ajj\r", "ajjj\r", "ajj\r" + long, "a\r127.0.0.1\rNAS\r\r" + port + "\r\r",
		"ajj\r" + long + "\r\r", "ajj\r" + long + "\r\r\t\t\t\r", "e\r", "e\r\r\r",
	}, menu...)
	for _, keys := range scenes {
		w, h := 80, 24
		a := &App{Size: func() (int, int) { return w, h }}
		m := headless(t, fixture(t))
		m.a = a
		m.a.Path = m.file.Path
		m.a.Getenv = env("TERM", "xterm-256color", "LANG", "C.UTF-8")
		m.type_(keys)
		for w = 0; w <= 25; w++ {
			for h = 0; h <= 5; h++ {
				m.last = ""
				func() {
					defer func() {
						if r := recover(); r != nil {
							t.Errorf("keys %q at %dx%d: %v", keys, w, h, r)
						}
					}()
					m.render(io.Discard)
				}()
			}
		}
	}
}

// A long host name gives way to the path in the header, never the other way round.
func TestHeaderHostGivesWay(t *testing.T) {
	for _, c := range []struct {
		host, note string
		space      int
		want       string
	}{
		{"nas", "no results yet", 40, "nas | no results yet"},
		{"runnervmdxvd2", "no results yet", 24, "runner~ | no results yet"},
		{"runnervmdxvd2", "no results yet", 18, "no results yet"},
		{"runnervmdxvd2", "", 8, "runnerv~"},
		{"runnervmdxvd2", "", 3, ""},
		{"pi", "", 2, "pi"},
		{"", "read-only", 40, "read-only"},
	} {
		if got := withHost(c.host, c.note, " | ", c.space); got != c.want {
			t.Errorf("%q, %q in %d: %q, want %q", c.host, c.note, c.space, got, c.want)
		}
	}
}
