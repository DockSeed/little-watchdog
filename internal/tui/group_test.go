// SPDX-FileCopyrightText: the little-watchdog contributors
// SPDX-License-Identifier: MIT

package tui

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/DockSeed/little-watchdog/internal/checks"
	"github.com/DockSeed/little-watchdog/internal/config"
	"github.com/DockSeed/little-watchdog/internal/state"
)

func TestHostOf(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"192.168.1.10", "192.168.1.10"},
		{"192.168.1.10:8096", "192.168.1.10"},
		{"http://192.168.1.10:2283/", "192.168.1.10"},
		{"https://192.168.1.10/health?x=1", "192.168.1.10"},
		{"http://user:pw@nas.lan:5000/a/b", "nas.lan"},
		{"NAS.lan", "nas.lan"},
		{"nas.lan.", "nas.lan"},
		{"nas.lan:22", "nas.lan"},
		{"https://Example.org", "example.org"},
		{"fe80::1", "fe80::1"},
		{"[fe80::1]", "fe80::1"},
		{"[fe80::1]:22", "fe80::1"},
		{"http://[2001:db8::5]:8080/x", "2001:db8::5"},
		{"https://[2001:db8::5]/", "2001:db8::5"},
		{"", ""},
	} {
		if got := hostOf(c.in); got != c.want {
			t.Errorf("hostOf(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// rowText is the rows as text: "# head", "@ host", or the entry's name.
func rowText(rows []lrow, ents []state.Entry) (out []string) {
	for _, r := range rows {
		switch {
		case r.host != "":
			out = append(out, "@ "+r.host)
		case r.hdr != "":
			out = append(out, "# "+r.hdr)
		default:
			out = append(out, ents[r.ent].Name)
		}
	}
	return
}

func TestBuildRowsGroupsByHost(t *testing.T) {
	e := func(typ, name string, rep checks.Status) state.Entry {
		return state.Entry{ID: typ + ":" + name, Type: typ, Name: name, Reported: rep}
	}
	es := []state.Entry{ // in state file order: type, then name
		e("cpu", "cpu", checks.OK),
		e("http", "immich", checks.OK), e("http", "jellyfin", checks.OK), e("http", "router web", checks.OK),
		e("http", "site", checks.OK), e("http", "v6 web", checks.OK),
		e("ping", "nas", checks.OK), e("ping", "router", checks.OK), e("ping", "v6", checks.OK),
		e("tcp", "gone", checks.OK), e("tcp", "ssh", checks.OK),
	}
	cfg := config.Defaults()
	cfg.MemMinAvail, cfg.DiskMinFree, cfg.TempMaxC = 0, 0, 0 // only the cpu: it has a state entry, the others are off
	cfg.Checks = []config.CheckSpec{
		{Type: "http", Name: "immich", Target: "http://192.168.1.10:2283/"},
		{Type: "http", Name: "jellyfin", Target: "http://192.168.1.10:8096"},
		{Type: "http", Name: "router web", Target: "http://192.168.1.9/"},
		{Type: "http", Name: "site", Target: "https://example.org/health"},
		{Type: "http", Name: "v6 web", Target: "http://[fe80::1]:80/"},
		{Type: "ping", Name: "nas", Target: "192.168.1.10"},
		{Type: "ping", Name: "router", Target: "192.168.1.9"},
		{Type: "ping", Name: "v6", Target: "fe80::1"},
		{Type: "tcp", Name: "ssh", Target: "192.168.1.10:22"}, // groups with the ping and web checks of its host
		{Type: "tcp", Name: "new", Target: "192.168.1.9:80"},  // in the config, no result yet: listed all the same
		// tcp:gone is in the state only: no host, it stays with the single checks
	}
	rows, ents, _ := buildRows(es, cfg)
	want := []string{
		"# This machine", "cpu", "memory", "disk", "temperature",
		"# Hosts", "@ 192.168.1.9", "router web", "new", "router",
		"@ 192.168.1.10", "immich", "jellyfin", "ssh", "nas",
		"@ fe80::1", "v6 web", "v6",
		"# Services", "site", "gone",
	}
	if got := rowText(rows, ents); !reflect.DeepEqual(got, want) {
		t.Fatalf("rows:\n%q\nwant\n%q", got, want)
	}
	if isOff(ents[0]) || !isOff(ents[1]) {
		t.Fatalf("cpu has a result, memory is off: %+v %+v", ents[0], ents[1])
	}
	// a state change moves nothing
	for i := range es {
		es[i].Reported, es[i].Fails = checks.FAIL, 3
	}
	rows2, ents2, _ := buildRows(es, cfg)
	if got := rowText(rows2, ents2); !reflect.DeepEqual(got, want) {
		t.Fatalf("rows moved after a state change:\n%q", got)
	}
}

// groupCfg: two checks on 127.0.0.1, one alone on h, and cpu.
func groupCfg(t *testing.T) string {
	sf := writeState(t,
		ent{"cpu", "cpu", "OK", "5% (20s avg)", 0, time.Time{}, time.Time{}},
		ent{"ping", "box", "OK", "ping answers, 1 ms", 0, time.Time{}, time.Time{}},
		ent{"http", "web", "OK", "web 200, 2 ms", 0, time.Time{}, time.Time{}},
		ent{"tcp", "dns", "OK", "port open, 0 ms", 0, time.Time{}, time.Time{}},
	)
	state.Beat(sf, time.Now())
	return newCfg(t, "TELEGRAM_TOKEN=1:a\nTELEGRAM_CHAT_ID=5\nSTATE_FILE="+sf+
		"\nPING_BOX=127.0.0.1\nHTTP_WEB=http://127.0.0.1:1/ name=\"web\" mode=lenient\nTCP_DNS=h:53\n")
}

func TestGroupsWithThePanel(t *testing.T) {
	r := start(t, &App{Path: groupCfg(t), Size: func() (int, int) { return 130, 30 }, Proc: fakeProc(t)})
	r.wait("load 1/5/15 min")
	rs := checkSize(t, r.frame(), 130, 30)
	lw, _ := splitW(130)
	has(t, rs[7], "Hosts")
	has(t, rs[8], "127.0.0.1", "2 checks") // the host line, with its checks below
	if col(rs[8], lw) != "│" {
		t.Fatalf("separator gone on the host line: %q", rs[8])
	}
	r.send("jjjj") // memory, disk, temperature, then the host line
	r.wait("│ 127.0.0.1")
	has(t, r.frame(), "web", "box") // the pane sums the host up, with each of its checks
	r.send("j")
	r.wait("Address   http://127.0.0.1:1/")
	r.send("\x03")
	r.finish()
}

func TestGroupsScroll(t *testing.T) { // with many checks the list scrolls; the cursor stays in view
	var es []ent
	var cfg strings.Builder
	for i := range 30 { // c00 .. c29 on 10.0.0.1 to 10.0.0.3 by turns
		n := fmt.Sprintf("c%02d", i)
		es = append(es, ent{"http", n, "OK", "answers", 0, time.Time{}, time.Time{}})
		fmt.Fprintf(&cfg, "HTTP_%s=http://10.0.0.%d:80/\n", strings.ToUpper(n), i%3+1)
	}
	sf := writeState(t, es...)
	state.Beat(sf, time.Now())
	r := start(t, &App{Path: newCfg(t, "STATE_FILE="+sf+"\n"+cfg.String()), Size: sized})
	r.wait("10.0.0.1")
	rs := check80(t, r.frame())
	has(t, rs[7], "Hosts")
	has(t, rs[8], "10.0.0.1", "10 checks")
	lacks(t, r.frame(), "c29")
	r.send(strings.Repeat("j", 4+3+29)) // four machine lines, three host lines, 29 checks down
	r.wait("c29: OK")
	rs = check80(t, r.frame())
	has(t, rs[20], "c29") // the last line of the list is the last row of the window
	has(t, r.frame(), "10.0.0.3")
	lacks(t, r.frame(), "This machine")
	has(t, rs[1], "State") // the column heads stay
	r.send(strings.Repeat("k", 100))
	r.wait("cpu: ")
	rs = check80(t, r.frame())
	has(t, rs[2], "This machine")
	r.send("\x03")
	r.finish()
}

// A check named like its host line, or like another check, is told apart by its kind: in the
// list and in the question before a removal. The config keeps its names: nothing is renamed.
func TestSameNamesAreToldApart(t *testing.T) {
	sf := writeState(t, ent{"cpu", "cpu", "OK", "5% (20s avg)", 0, time.Time{}, time.Time{}})
	state.Beat(sf, time.Now())
	body := "STATE_FILE=" + sf + "\nPING_PI=pi.lan name=\"pi.lan\"\nHOST_PI_2=pi.lan:22 name=\"pi.lan\"\nTCP_PI_22=pi.lan:22 name=\"pi.lan:22\"\n" +
		"PING_SOLO=solo.lan name=\"solo.lan\"\nPING_BOX=192.0.2.7 name=\"box\"\nTCP_BOX_80=192.0.2.7:80 name=\"192.0.2.7\"\n"
	p := newCfg(t, body)
	before := read(t, p)
	r := start(t, &App{Path: p, Size: sized})
	r.wait("solo.lan")
	f := r.frame()
	check80(t, f)
	has(t, f, "checking pi.lan              3 checks", "  pi.lan (ping) ", "  pi.lan (up check) ", "  pi.lan:22 ", "  192.0.2.7 (port) ", "  box ", " solo.lan ")
	lacks(t, f, "solo.lan (ping)", "box (ping)")
	r.send("jjjjj") // memory, disk, temperature, host 192.0.2.7, its port: named like the host line
	r.wait("192.0.2.7 (port): checking")
	r.send("d")
	r.wait("Remove 192.0.2.7 (port)?")
	r.send("\x1bjj") // box, the host line pi.lan
	r.send("d")
	r.wait("Remove all 3 checks of pi.lan?")
	has(t, flat(r.frame()), "pi.lan:22, pi.lan (up check), pi.lan (ping).")
	r.send("\x1bjjje") // its checks; the last is the ping: the form shows the name as the config has it
	r.wait("Checked again first")
	has(t, r.frame(), "Address   pi.lan", "Name      pi.lan ___")
	lacks(t, r.frame(), "(ping)")
	if read(t, p) != before {
		t.Fatal("the config was touched")
	}
	r.send("\x1b\x03")
	r.finish()
}

// Two checks with the same name and the same kind are told apart by their address, in the list
// and before a removal; a password in the address never shows.
func TestSameNameSameKindShowsTheAddress(t *testing.T) {
	sf := writeState(t, ent{"cpu", "cpu", "OK", "5% (20s avg)", 0, time.Time{}, time.Time{}})
	state.Beat(sf, time.Now())
	p := newCfg(t, "STATE_FILE="+sf+"\nHTTP_W1=http://user:secret@a.example/ name=\"Wiki\"\nHTTP_W2=http://b.example/ name=\"Wiki\"\n")
	r := start(t, &App{Path: p, Size: sized})
	r.wait("Services")
	f := r.frame()
	check80(t, f)
	has(t, f, " Wiki (http://***@a.example/) ", " Wiki (http://b.example/) ")
	lacks(t, f, "secret", "(web)")
	r.send("jjjjd") // memory, disk, temperature, the first Wiki
	r.wait("Remove Wiki (http://***@a.example/)?")
	lacks(t, r.frame(), "secret")
	r.send("\x1b\x03")
	r.finish()
}
