// SPDX-FileCopyrightText: the little-watchdog contributors
// SPDX-License-Identifier: MIT

package tui

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DockSeed/little-watchdog/internal/checks"
	"github.com/DockSeed/little-watchdog/internal/config"
)

func TestAddrOf(t *testing.T) {
	for _, c := range []struct{ in, want string }{{"192.168.1.10", "192.168.1.10"}, {"nas.lan", "nas.lan"}, {"fe80::1", "[fe80::1]"}} {
		if got := addrOf(c.in); got != c.want {
			t.Errorf("addrOf(%q) = %q", c.in, got)
		}
		// the filled-in host plus a port is an address the form takes
		if ws, err := config.Detect(addrOf(c.in) + ":8096"); err != nil || len(ws) != 1 || hostOf(ws[0].Target) != c.in {
			t.Errorf("%q:8096: %v %v", addrOf(c.in), ws, err)
		}
	}
}

// The kinds of the list in Add check, by row.
const (
	kHost = iota
	kTCP
	kHTTP
	kPing
)

// openAdd goes from the list to the mask of kind k.
func openAdd(r *rig, k int) {
	r.send("a")
	r.wait("What do you want to watch?")
	r.send(strings.Repeat("j", k) + "\r")
	r.wait([]string{"Up check  ", "Ports", "Page must contain", "Address"}[k])
}

// listener is a TCP port that accepts, as "host:port" and as the port alone.
func listener(t *testing.T) (addr, port string) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	addr = ln.Addr().String()
	return addr, addr[strings.LastIndex(addr, ":")+1:]
}

func TestAddOnAHostOffersItsPortFirstAndEveryKind(t *testing.T) {
	_, port := listener(t)
	p := groupCfg(t)
	r := start(t, &App{Path: p, Size: sized})
	r.wait("127.0.0.1")
	rs := check80(t, r.frame())
	has(t, rs[8], "127.0.0.1", "2 checks") // the host line
	has(t, rs[9], "web")
	has(t, rs[10], "box")
	has(t, rs[12], "OK", "dns") // alone on h: no host line
	r.send("jjjjjj")            // memory, disk, temperature, the host, web, box
	r.wait("box: OK")
	r.send("a") // every kind stays reachable; one more port of this host is the first choice
	r.wait("What do you want to watch?")
	f := r.frame()
	check80(t, f)
	has(t, f, "(•) TCP port on 127.0.0.1", "( ) Host", "( ) TCP port", "( ) HTTP(S)", "( ) Ping", "( ) This machine")
	r.send("jjj\r") // Host, TCP port, HTTP(S)
	r.wait("Page must contain")
	r.send("\x1ba\r") // back to the list; a and Enter: the port form of this host
	r.wait("Port numbers with commas")
	f = r.frame()
	check80(t, f)
	has(t, f, "TCP port", "127.0.0.1", "[ Check ]")
	r.send(port + "\rWeb two\r")
	r.wait("The check works. Save adds it.")
	has(t, r.frame(), "✓ Web two: port open")
	before := read(t, p)
	r.send("\r") // Save
	r.wait("Added Web two.")
	if got := read(t, p); got != before+"TCP_WEB_TWO=127.0.0.1:"+port+` name="Web two"`+"\n" {
		t.Fatalf("%q", got)
	}
	r.send("x") // any key: back to the list
	r.wait("Enter details")
	r.send("\x03")
	r.finish()
}

func TestAddWithoutAHostOpensTheList(t *testing.T) {
	p := groupCfg(t)
	r := start(t, &App{Path: p, Size: sized})
	r.wait("cpu: OK")
	r.send("a") // cpu has no address
	r.wait("What do you want to watch?")
	has(t, r.frame(), "Host", "TCP port", "HTTP(S)", "Ping", "a device (NAS, Pi, router): is it on, and do its services answer?")
	r.send("\x1b") // Esc leads back to the list
	r.wait("Enter details")
	r.send("\x03")
	r.finish()
}

func TestAddFromStatusIsLockedReadOnly(t *testing.T) {
	skipRoot(t)
	p := groupCfg(t)
	dir := filepath.Dir(p)
	os.Chmod(dir, 0o500)
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	r := start(t, &App{Path: p, Size: sized})
	r.wait("cpu: OK")
	r.send("jja")
	r.wait(wantGroup)
	lacks(t, r.frame(), "What do you want", "[ Check ]")
	r.send("\x03")
	r.finish()
}

// host:p1,p2 saves one TCP check per port and shows one result line each.
func TestAddSeveralPorts(t *testing.T) {
	var ps []string
	for range 2 {
		_, p := listener(t)
		ps = append(ps, p)
	}
	p := aliveCfg(t, "")
	r := start(t, &App{Path: p, Size: sized})
	openAdd(r, kTCP)
	r.send("127.0.0.1:" + ps[0] + ", " + ps[1] + "," + ps[0] + "\r\rNAS\r")
	r.wait("All 2 checks work.")
	f := r.frame()
	has(t, f, "✓ NAS "+ps[0]+": port open", "✓ NAS "+ps[1]+": port open")
	if read(t, p) != "STATE_FILE="+cfgValue(t, p, "STATE_FILE")+"\n" {
		t.Fatalf("written before Save:\n%s", read(t, p))
	}
	r.send("\r") // Save
	r.wait("Saved.")
	got := read(t, p)
	for _, want := range []string{
		"\nTCP_NAS_" + ps[0] + "=127.0.0.1:" + ps[0] + ` name="NAS ` + ps[0] + `"` + "\n",
		"\nTCP_NAS_" + ps[1] + "=127.0.0.1:" + ps[1] + ` name="NAS ` + ps[1] + `"` + "\n",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in\n%s", want, got)
		}
	}
	if strings.Count(got, "TCP_") != 2 {
		t.Fatalf("a port named twice is two checks:\n%s", got)
	}
	r.send("\x03")
	r.finish()
}

// Control and hidden characters in any field of the mask are refused, with the field named.
func TestMaskRefusesControlCharacters(t *testing.T) {
	for _, c := range []struct {
		name string
		kind int
		keys string // opens the mask
		idx  int
	}{
		{"host name", kHost, "a\r", 1}, {"tcp address", kTCP, "aj\r", 0}, {"tcp name", kTCP, "aj\r", 1},
		{"http url", kHTTP, "aj" + "j\r", 0}, {"http name", kHTTP, "ajj\r", 1}, {"http text", kHTTP, "ajj\r", 3},
	} {
		for _, bad := range []string{"a\x1b[31mb", "a\x07b", "a\x7fb", "a\u0085b", "a‮b", "a\tb", "a\nb"} {
			m := headless(t, aliveCfg(t, ""))
			m.type_(c.keys)
			f := m.form
			f.vals[0] = "127.0.0.1"
			if c.kind == kTCP || c.kind == kHTTP {
				f.vals[0] = "127.0.0.1:80"
			}
			if c.kind == kHTTP {
				f.vals[0] = "http://127.0.0.1/"
			}
			f.vals[c.idx] = bad
			_, err := m.maskPlan(f)
			if err == nil || !strings.Contains(err.Error(), f.spec.labels[c.idx]) {
				t.Errorf("%s %q: err = %v", c.name, bad, err)
			}
		}
	}
}

// The notes of the result view do not print the password of a URL.
func TestResultNotesHideUserInfo(t *testing.T) {
	m := headless(t, aliveCfg(t, "HTTP_OLD=https://bob:hunter2@old.example/x name=\"old.example\"\nHTTP_TWIN=https://bob:hunter2@new.example/x\n"))
	for i := 0; i < 8 && (m.form == nil || m.form.mk == nil); i++ { // Edit the first URL check
		m.type_("\x1bj")
		m.type_("e")
	}
	f := m.form
	if f == nil || f.mk == nil || f.mk.edit == nil {
		t.Fatalf("no edit mask: %+v", f)
	}
	f.vals[0] = "https://bob:hunter2@new.example/x"
	pl, err := m.maskPlan(f)
	if err != nil {
		t.Fatal(err)
	}
	f.mk.pl = pl
	m.maskResult(f, []checks.Result{{Status: checks.OK, Value: "ok"}})
	if f.mk.note == "" {
		t.Fatal("no note")
	}
	if strings.Contains(f.mk.note, "hunter2") || strings.Contains(f.mk.note, "bob") {
		t.Errorf("note shows the user info: %s", f.mk.note)
	}
	if !strings.Contains(f.mk.note, "already watched") || !strings.Contains(f.mk.note, "out of date") {
		t.Errorf("both notes expected: %s", f.mk.note)
	}
}

// The texts a beginner reads say in everyday words when to pick a kind, with an example, and
// what the port numbers stand for; the longest list (opened on a host) fits 80x24 in full.
func TestBeginnerTextsFit80(t *testing.T) {
	r := start(t, &App{Path: groupCfg(t), Size: sized})
	r.wait("127.0.0.1")
	r.send("jjjja") // memory, disk, temperature, the host
	r.wait("What do you want to watch?")
	f := r.frame()
	check80(t, f)
	has(t, flat(f), "TCP port on 127.0.0.1 one more service of this device, e.g. 22 (SSH) or 443 (web page)",
		"a device (NAS, Pi, router): is it on, and do its services answer?", "Example: nas.lan with ports 22 and 443. Not sure? Take this.",
		"one service of a device, by its port. Example: nas.lan:22 (SSH)",
		"a web page or web interface. Example: http://nas.lan:8080",
		"only whether a device is reachable at all. Example: 192.168.1.10",
		"of the computer little-wd runs on. Already on; here you switch them off or choose disks.",
		"Nothing is saved before you have seen the result of a check.", "Enter choose")
	r.send("\r") // the port form of this host
	r.wait("Port numbers with commas")
	has(t, flat(r.frame()), "for example 22 (SSH), 80 and 443 (web page). One check per port: OK when the port answers.")
	r.send("\x1baj\r\t\t\t") // Host form: Name, Up check, TCP ports
	r.wait("Windows shares")
	f = r.frame()
	check80(t, f)
	has(t, flat(f), "by port number, with commas: 22 is SSH, 80 and 443 a web page, 445 Windows shares. One check per port.")
	r.send("\x1b\x03")
	r.finish()
}
