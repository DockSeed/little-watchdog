// SPDX-FileCopyrightText: the little-watchdog contributors
// SPDX-License-Identifier: MIT

package tui

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DockSeed/little-watchdog/internal/checks"
	"github.com/DockSeed/little-watchdog/internal/config"
	"github.com/DockSeed/little-watchdog/internal/state"
	"github.com/DockSeed/little-watchdog/internal/testfake"
)

func TestDecode(t *testing.T) {
	cases := []struct {
		in   string
		want []Key
	}{
		{"\x1b[A\x1b[B\x1b[C\x1b[D", []Key{{Code: Up}, {Code: Down}, {Code: Right}, {Code: Left}}},
		{"\x1bOA", []Key{{Code: Up}}},
		{"\x1b", []Key{{Code: Esc}}},
		{"\r\n", []Key{{Code: Enter}, {Code: Enter}}},
		{"\x7f\x08", []Key{{Code: Backspace}, {Code: Backspace}}},
		{"\x03", []Key{{Code: CtrlC}}},
		{"\t", []Key{{Code: Tab}}},
		{"aä€", []Key{{Rune, 'a'}, {Rune, 'ä'}, {Rune, '€'}}},
		{"\x1b[3~x", []Key{{Code: Del}, {Rune, 'x'}}},
		{"\x1b[H\x1b[F\x1b[1~\x1b[4~\x12", []Key{{Code: Home}, {Code: End}, {Code: Home}, {Code: End}, {Code: CtrlR}}},
		{"\x1b[1;5Ax", []Key{{Code: Up}, {Rune, 'x'}}},
		{"\x01\x00", nil},
	}
	for _, c := range cases {
		if got := Decode([]byte(c.in)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("Decode(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// rig runs the TUI on a pipe; keys go in as bytes, the last drawn frame is inspected.
type rig struct {
	t        *testing.T
	in       *io.PipeWriter
	out      *syncBuf
	done     chan error
	restored atomic.Bool
}

func start(t *testing.T, a *App) *rig {
	return startAs(t, a, "", "alice", nil) // a user who is not in the group, whoever runs the tests
}

// startAs is start with a fake group set before the first frame (see setGroup).
func startAs(t *testing.T, a *App, members, user string, groups []int) *rig {
	if sf := config.LenientStateFile(a.Path, config.DefaultStateFile); strings.HasPrefix(sf, "/var/lib/little-watchdog") {
		t.Fatalf("this test would read the host's state file %s: give the config a STATE_FILE", sf)
	}
	setGroup(t, members, user, groups)
	if a.Getenv == nil {
		a.Getenv = env("TERM", "xterm-256color", "LANG", "C.UTF-8")
	}
	pr, pw := io.Pipe()
	r := &rig{t: t, in: pw, out: &syncBuf{}, done: make(chan error, 1)}
	a.Setup = func() (func(), error) { return func() { r.restored.Store(true) }, nil }
	a.Tick = 50 * time.Millisecond
	go func() { r.done <- a.Loop(context.Background(), pr, r.out) }()
	t.Cleanup(func() { pw.Close() })
	return r
}

var sgrRe = regexp.MustCompile("\x1b\\[[0-9;]*m")

// raw is the last drawn frame with its escape sequences.
func (r *rig) raw() string {
	s := r.out.String()
	i := strings.LastIndex(s, "\x1b[H")
	if i < 0 {
		return ""
	}
	return s[i+3:]
}

// frame is the last drawn frame as plain rows.
func (r *rig) frame() string { return sgrRe.ReplaceAllString(r.raw(), "") }

func (r *rig) send(s string) { r.t.Helper(); r.in.Write([]byte(s)) }

// welcomeToTelegram leaves the first-start greeting by Esc and opens Telegram from the menu (m).
func (r *rig) welcomeToTelegram() {
	r.t.Helper()
	r.wait("Welcome to")
	r.send("\x1b")
	r.wait("Last result")
	r.send("m")
	r.wait("Dead-man's switch")
	r.send("\r") // Telegram is the first item
}

func (r *rig) wait(sub string) {
	r.t.Helper()
	for i := 0; i < 400; i++ {
		if strings.Contains(r.frame(), sub) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	r.t.Fatalf("never saw %q in:\n%s", sub, r.frame())
}

func (r *rig) waitNot(sub string) {
	r.t.Helper()
	for i := 0; i < 400; i++ {
		if !strings.Contains(r.frame(), sub) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	r.t.Fatalf("still seeing %q in:\n%s", sub, r.frame())
}

func (r *rig) finish() {
	r.t.Helper()
	select {
	case err := <-r.done:
		if err != nil {
			r.t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		r.t.Fatal("loop did not end")
	}
	if !r.restored.Load() || !strings.HasSuffix(r.out.String(), "\x1b[?25h\x1b[?1049l") {
		r.t.Fatal("terminal not restored")
	}
}

// aliveCfg is a config whose daemon has just beaten, so "Saved" may promise a reload.
func aliveCfg(t *testing.T, body string) string {
	t.Helper()
	sf := filepath.Join(t.TempDir(), "state.json")
	if err := state.Beat(sf, time.Now()); err != nil {
		t.Fatal(err)
	}
	return newCfg(t, "STATE_FILE="+sf+"\n"+body)
}

// etcPath is a not yet existing config file in an existing directory (the tmpfiles.d one).
func etcPath(t *testing.T) string { return filepath.Join(t.TempDir(), "lw.env") }

func newCfg(t *testing.T, body string) string {
	p := filepath.Join(t.TempDir(), "lw.env")
	os.WriteFile(p, []byte(body), 0o600)
	return p
}

func read(t *testing.T, p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// setGroup points the group lookup at a fake group file (members "" = none) and user.
func setGroup(t *testing.T, members, user string, groups []int) {
	t.Helper()
	f := filepath.Join(t.TempDir(), "group")
	os.WriteFile(f, []byte("root:x:0:\nlittle-wd:x:55555:"+members+"\n"), 0o600)
	og, ou, op := config.GroupFile, config.CurrentUser, config.ProcessGroups
	config.GroupFile, config.CurrentUser, config.ProcessGroups = f, func() string { return user }, func() ([]int, error) { return groups, nil }
	t.Cleanup(func() { config.GroupFile, config.CurrentUser, config.ProcessGroups = og, ou, op })
}

func env(kv ...string) func(string) string {
	m := map[string]string{}
	for i := 0; i < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return func(k string) string { return m[k] }
}

// rows splits a plain frame into its terminal rows.
func rows(f string) []string { return strings.Split(f, "\r\n") }

// check80 asserts the frame is exactly 24 rows of 80 cells.
func check80(t *testing.T, f string) []string {
	t.Helper()
	rs := rows(f)
	if len(rs) != 24 {
		t.Fatalf("rows: %d\n%s", len(rs), f)
	}
	for i, r := range rs {
		if n := len([]rune(r)); n != 80 {
			t.Fatalf("row %d has %d cells: %q", i, n, r)
		}
	}
	return rs
}

func has(t *testing.T, f string, subs ...string) {
	t.Helper()
	for _, s := range subs {
		if !strings.Contains(f, s) {
			t.Fatalf("missing %q in:\n%s", s, strings.ReplaceAll(f, "\r\n", "\n"))
		}
	}
}

func lacks(t *testing.T, f string, subs ...string) {
	t.Helper()
	for _, s := range subs {
		if strings.Contains(f, s) {
			t.Fatalf("unexpected %q in:\n%s", s, strings.ReplaceAll(f, "\r\n", "\n"))
		}
	}
}

type ent struct {
	typ, name, rep, value string
	fails                 int
	down, msg             time.Time
}

// writeState writes a state file with entries and returns its path.
func writeState(t *testing.T, es ...ent) string {
	t.Helper()
	var parts []string
	now := time.Now()
	for _, e := range es {
		j := fmt.Sprintf(`"%s:%s":{"name":%q,"type":%q,"reported":%q,"since":%q,"fails":%d,"value":%q`,
			e.typ, e.name, e.name, e.typ, e.rep, now.Add(-29*time.Second).Format(time.RFC3339), e.fails, e.value)
		if !e.down.IsZero() {
			j += `,"down_since":"` + e.down.Format(time.RFC3339) + `"`
		}
		if !e.msg.IsZero() {
			j += `,"last_msg_at":"` + e.msg.Format(time.RFC3339) + `"`
		}
		j += `,"last_run":"` + now.Add(-3*time.Minute).Format(time.RFC3339) + `"`
		parts = append(parts, j+"}")
	}
	p := filepath.Join(t.TempDir(), "state.json")
	os.WriteFile(p, []byte(`{"version":1,"checks":{`+strings.Join(parts, ",")+`}}`), 0o600)
	return p
}

var sized = func() (int, int) { return 80, 24 }

// fixture: a check set with every kind of check (shortened).
func fixture(t *testing.T) (cfg string) {
	down := time.Now().Add(-10 * time.Minute)
	sf := writeState(t,
		ent{"http", "nextcloud", "OK", "HTTP 200 in 2ms", 0, time.Time{}, time.Time{}},
		ent{"http", "photos", "FAIL", "dial tcp 192.0.2.12:2283: connect: connection refused", 3, down, down.Add(time.Minute)},
		ent{"tcp", "dns", "OK", "port open, 0 ms", 0, time.Time{}, time.Time{}},
		ent{"host", "router", "OK", "port open, 2 ms", 0, time.Time{}, time.Time{}},
		ent{"cpu", "cpu", "OK", "5% (20s avg)", 0, time.Time{}, time.Time{}},
		ent{"disk", "disk /", "OK", "77% free", 0, time.Time{}, time.Time{}},
		ent{"temp", "temperature", "OK", "33.6 C", 0, time.Time{}, time.Time{}},
	)
	state.Beat(sf, time.Now())
	return newCfg(t, "TELEGRAM_TOKEN=1:a\nTELEGRAM_CHAT_ID=5\nDEADMAN_URL=https://x.example/p\nSTATE_FILE="+sf+
		"\nHTTP_NEXTCLOUD=http://192.0.2.12:80/\nHTTP_PHOTOS=http://192.0.2.12:2283/\nTCP_DNS=h:53\nHOST_ROUTER=198.51.100.20:443\n")
}

func TestStart80(t *testing.T) { // the start screen is the list, one column at 80x24
	r := start(t, &App{Path: fixture(t), Size: sized})
	r.wait("Last result")
	f := r.frame()
	rs := check80(t, f)
	has(t, rs[0], "little-wd  › Status", "1 FAIL")
	has(t, rs[1], "State", "Check", "Last result", "Since")
	has(t, rs[2], "This machine")
	has(t, rs[3], "OK", "cpu", "5% (20s avg)")
	has(t, rs[4], "checking", "memory", "no result yet") // configured, the daemon has no result yet
	has(t, rs[7], "Hosts")
	has(t, rs[8], "FAIL", "192.0.2.12", "2 checks, 1 FAIL")
	has(t, rs[9], "OK", "nextcloud", "HTTP 200 in 2ms")
	hasAt(t, rs[9], -29*time.Second)
	has(t, rs[10], "FAIL", "photos")
	hasAt(t, rs[10], -10*time.Minute) // FAIL: since the first failed check
	has(t, rs[11], "Services")
	has(t, rs[12], "OK", "dns", "port open, 0 ms")
	has(t, rs[13], "OK", "router", "port open, 2 ms")
	if strings.Contains(f, "│") || strings.Contains(f, "╭") {
		t.Fatalf("no frame, no second column below 100:\n%s", f)
	}
	lacks(t, f, "Type  ")
	has(t, rs[21], "cpu: OK since")
	has(t, rs[23], "↑↓ move", "Enter details", "a add", "e edit", "d remove", "m menu", "? help", "q quit")
	r.send("jjjjjj")
	r.wait("photos: FAIL since")
	has(t, r.frame(), "after 3 tries failed in a row")
	// cursor on photos: the FAIL row is the bar; move away and the mark turns red
	r.send("k")
	r.wait("nextcloud: OK")
	has(t, r.raw(), "1;38;5;203;48;5;234mFAIL")
	r.send("\x03")
	r.finish()
}

func TestDetails80(t *testing.T) { // narrow: Enter shows the check in full, Esc comes back
	r := start(t, &App{Path: fixture(t), Size: sized})
	r.send("jjjjjj\r")
	r.wait("Address")
	f := r.frame()
	rs := check80(t, f)
	has(t, rs[0], "little-wd  › Status › Details")
	has(t, f, "photos", "Type", "http://192.0.2.12:2283/", "FAIL since", "after 3 tries failed in a row", "connection refused", "Telegram", "last message")
	lacks(t, f, "Last result", "Hosts") // the list is not behind it
	has(t, rs[23], "Esc back")
	has(t, r.raw(), "1;38;5;203;48;5;234m")
	r.send("\x1b")
	r.wait("Last result")
	r.send("\x03")
	r.finish()
}

func TestAdd80(t *testing.T) { // add check: the list, then the short mask of one kind
	r := start(t, &App{Path: fixture(t), Size: sized})
	r.send("a")
	r.wait("What do you want to watch?")
	f := r.frame()
	rs := check80(t, f)
	has(t, rs[0], "little-wd  › Status › Add check")
	has(t, f, "(•) Host", "( ) TCP port", "( ) HTTP(S)", "( ) Ping", "a web page or web interface", "only whether a device is reachable at all",
		"a device (NAS, Pi, router): is it on, and do its services answer?")
	lacks(t, f, "tick")
	r.send("\r") // Host
	r.wait("Up check  ")
	f = r.frame()
	check80(t, f)
	has(t, f, "Address", "Name", "(•) Ping", "( ) TCP port", "( ) none", "TCP ports", "[ Check ]  [ Cancel ]",
		"One IP address or host name")
	lacks(t, f, "Kind", "URL", "Saved at once", "Up port", "nothing ")
	if strings.Index(f, "Address") > strings.Index(f, "Name ") {
		t.Fatal("Name above Address")
	}
	r.send("\t\t") // Name, Alive: Space chooses
	r.wait("Left/Right or Space chooses")
	r.send(" ")
	r.wait("(•) TCP port")
	has(t, r.frame(), "Up port") // the port field shows only for this choice
	r.send("\x1b")               // Esc leaves the mask
	r.wait("Last result")
	r.send("\x03")
	r.finish()
}

func TestRemoveConfirm80(t *testing.T) { // d asks first, in the view, not over it
	p := fixture(t)
	r := start(t, &App{Path: p, Size: sized})
	r.send("jjjjjjd") // cpu, memory, disk, temperature, host, nextcloud, photos
	r.wait("Remove photos?")
	f := r.frame()
	rs := check80(t, f)
	has(t, rs[0], "Status › Remove check")
	has(t, f, "It is no longer checked or reported.", "[ Remove ]  [ Cancel ]")
	has(t, rs[23], "Tab next button", "Enter choose", "Esc cancel")
	r.send("\r") // the dialog starts on Cancel: d Enter removes nothing
	r.waitNot("Remove photos?")
	if has(t, r.frame(), "Last result"); !strings.Contains(read(t, p), "HTTP_PHOTOS") {
		t.Fatal("Enter on the fresh dialog removed the check")
	}
	r.send("d\x1b") // Esc answers no, too
	r.waitNot("Remove photos?")
	r.send("d")
	r.wait("Remove photos?")
	r.send("\t\r") // Tab to Remove
	r.wait("Removed photos.")
	if strings.Contains(read(t, p), "HTTP_PHOTOS") {
		t.Fatal(read(t, p))
	}
	r.send("\x03")
	r.finish()
}

func TestTelegram80(t *testing.T) { // Telegram setup
	const tok = "123456:SECRETTOKEN"
	f, srv := testfake.Start(tok)
	defer srv.Close()
	p := etcPath(t)
	r := start(t, &App{Path: p, APIURL: srv.URL, PollWindow: 5 * time.Minute, Size: sized})
	r.welcomeToTelegram()
	r.wait("Bot token")
	check80(t, r.frame())
	r.send(tok + "\r")
	r.wait("/start ")
	fr := r.frame()
	rs := check80(t, fr)
	has(t, rs[0], "little-wd  › Status › Telegram setup")
	has(t, fr, "[✓] 1  Bot token", "accepted, bot @", "[✓] 2  Webhook", "none set", "[ ] 3  Link your chat", "[ ] 4  Test message", "waiting until ", "[ Cancel ]")
	has(t, rs[23], "Esc cancel")
	lacks(t, r.out.String(), tok)
	_, rest, _ := strings.Cut(fr, "/start ")
	f.AddMessage(777, "/start "+rest[:6])
	r.wait("Saved")
	r.send("x")
	r.wait("Last result")
	r.send("\x03")
	r.finish()
}

func TestTelegramWebhookDialog(t *testing.T) {
	f, srv := testfake.Start("1:a")
	defer srv.Close()
	f.Set(func(f *testfake.Telegram) { f.Webhook = "https://example.org/hook" })
	r := start(t, &App{Path: filepath.Join(t.TempDir(), "lw.env"), APIURL: srv.URL, PollWindow: time.Minute, Size: sized})
	r.welcomeToTelegram()
	r.send("1:a\r")
	r.wait("[ Delete webhook ]")
	has(t, r.frame(), "Delete the webhook now?", "[ Cancel ]")
	r.send("\x1b")
	r.wait("aborted: webhook still set")
	r.send("x")
	r.send("\x03")
	r.finish()
}

func TestExplore80(t *testing.T) { // explore mode: the list is there, every change says what is missing
	skipRoot(t)
	p := fixture(t)
	os.Chmod(p, 0)
	t.Cleanup(func() { os.Chmod(p, 0o600) })
	r := start(t, &App{Path: p, Size: sized})
	r.wait("Last result")
	rs := check80(t, r.frame())
	has(t, rs[0], "explore mode, no changes")
	for _, k := range []string{"a", "e", "d"} {
		r.send(k)
		r.wait(wantGroup)
		r.send("x")
		r.wait("Last result")
	}
	r.send("m") // the menu: locked items are grey, the way out shows at once
	r.wait("locked, see the hint below")
	r.wait("Needs group little-wd: sudo usermod -aG little-wd alice,")
	has(t, r.raw(), "38;5;245") // greyed
	r.send("\x03")
	r.finish()
}

func TestReadOnlyHeader(t *testing.T) {
	skipRoot(t)
	p := newCfg(t, "TCP_B=h:1\n")
	dir := filepath.Dir(p)
	os.Chmod(dir, 0o500)
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	r := start(t, &App{Path: p, Size: sized})
	r.wait("read-only")
	r.send("\x03")
	r.finish()
}

func TestHelp80(t *testing.T) {
	r := start(t, &App{Path: fixture(t), Size: sized})
	r.send("?")
	r.wait("never quits")
	f := r.frame()
	rs := check80(t, f)
	has(t, rs[0], "Status › Help")
	has(t, f, "move in the list", "Enter", "add a check", "edit a check", "remove a check", "menu:", "quit (asks first)", "Esc", "Since: when that state", "checking (no result yet")
	lacks(t, f, "Last result", "From 100 columns")
	has(t, rs[23], "Esc back")
	r.send("\x1b")
	r.wait("Last result")
	lacks(t, r.frame(), "never quits")
	r.send("\x03")
	r.finish()
}

func TestASCIIFallback(t *testing.T) {
	for name, e := range map[string]func(string) string{
		"vt100":  env("TERM", "vt100", "LANG", "C.UTF-8"),
		"nolang": env("TERM", "xterm-256color", "LANG", "C"),
		"lcall":  env("TERM", "xterm", "LANG", "de_DE.UTF-8", "LC_ALL", "C"),
	} {
		t.Run(name, func(t *testing.T) {
			r := start(t, &App{Path: fixture(t), Size: sized, Getenv: e})
			r.wait("Last result")
			f := r.frame()
			check80(t, f)
			has(t, f, "^v move", "little-wd  > Status", "OK")
			lacks(t, f, "╭", "│", "↑", "›", "─")
			r.send("m")
			r.wait("Notifications")
			r.send("\r")
			r.wait("Bot token")
			r.send("\x1b")
			r.send("\x03")
			r.finish()
		})
	}
}

func TestASCIIMarks(t *testing.T) {
	f, srv := testfake.Start("1:a")
	defer srv.Close()
	_ = f
	r := start(t, &App{Path: filepath.Join(t.TempDir(), "lw.env"), APIURL: srv.URL, PollWindow: time.Minute, Size: sized,
		Getenv: env("TERM", "vt100")})
	r.welcomeToTelegram()
	r.send("1:a\r")
	r.wait("/start ")
	has(t, r.frame(), "[x] 1  Bot token", "[ ] 3  Link your chat")
	lacks(t, r.frame(), "✓")
	r.send("\x1b")
	r.wait("Cancelled")
	r.send("x")
	r.send("\x03")
	r.finish()
}

func TestNoColor80(t *testing.T) {
	r := start(t, &App{Path: fixture(t), Size: sized, Getenv: env("NO_COLOR", "1", "TERM", "xterm-256color", "LANG", "C.UTF-8")})
	r.wait("Last result")
	check80(t, r.frame())
	raw := r.raw()
	lacks(t, raw, "38;5;", "48;5;", ";40m", ";46m", "203")
	has(t, raw, "\x1b[0;1;7m") // header: bold + reverse
	has(t, raw, "\x1b[0;7m")   // cursor bar is reverse video
	r.send("\x03")
	r.finish()
}

func TestSixteenColours(t *testing.T) {
	r := start(t, &App{Path: fixture(t), Size: sized, Getenv: env("TERM", "linux", "LANG", "C.UTF-8")})
	r.wait("Last result")
	lacks(t, r.raw(), "38;5;")
	has(t, r.raw(), "30;46")
	r.send("\x03")
	r.finish()
}

func TestLongInputField(t *testing.T) { // a long URL typed into the mask scrolls inside a field of fixed width
	long := "https://example.org/" + strings.Repeat("abcdefghij/", 12) + "end"
	if len(long) <= 100 {
		t.Fatal("test URL too short")
	}
	for _, sz := range [][2]int{{80, 24}, {200, 50}} {
		r := start(t, &App{Path: newCfg(t, "TELEGRAM_TOKEN=1:a\n"), Size: func() (int, int) { return sz[0], sz[1] }})
		openAdd(r, kHTTP)
		r.send(long)
		r.wait("end ")
		rs := rows(r.frame())
		for _, row := range rs {
			if strings.Contains(row, "end ") {
				m := regexp.MustCompile(`URL\s+(<\S+\s)`).FindStringSubmatch(row)
				if m == nil {
					t.Fatalf("%v: no start marker: %q", sz, row)
				}
				if n := len([]rune(m[1])); n > maxField { // the field stops at maxField, whatever the width
					t.Fatalf("%v: field of %d cells", sz, n)
				}
			}
		}
		r.send("\x1b[B") // Name field: the unfocused address shows its beginning with '>'
		r.wait("Optional. Shown in the list")
		has(t, r.frame(), "https://example.org/abcdefghij", ">")
		r.send("\x03")
		r.finish()
	}
	r2 := start(t, &App{Path: newCfg(t, "TELEGRAM_TOKEN=1:a\n"), Size: sized, Getenv: env("TERM", "vt100")}) // the same in ASCII
	openAdd(r2, kHTTP)
	r2.send(long)
	r2.wait("end ")
	if !regexp.MustCompile(`URL\s+<`).MatchString(r2.frame()) {
		t.Fatal("no start marker in ASCII")
	}
	r2.send("\x03")
	r2.finish()
}

func TestLongValuesDisplay(t *testing.T) {
	url := "http://192.0.2.12:2283/" + strings.Repeat("segment/", 15) + "end"
	val := "dial tcp: " + strings.Repeat("x", 120) + "ENDVALUE"
	sf := writeState(t, ent{"http", "photos", "FAIL", val, 3, time.Now().Add(-time.Hour), time.Time{}})
	p := newCfg(t, "STATE_FILE="+sf+"\nHTTP_PHOTOS="+url+"\n")
	r := start(t, &App{Path: p, Size: sized})
	r.wait("FAIL     photos")
	rs := check80(t, r.frame())
	has(t, rs[8], "FAIL     photos", "~") // list row cut at the edge
	r.send("jjjj\r")
	r.wait("Address")
	f := r.frame()
	check80(t, f)
	// the whole URL and value are on screen, wrapped over rows
	flat := strings.ReplaceAll(strings.NewReplacer(" ", "", "Address", "", "Result", "").Replace(f), "\r\n", "")
	if !strings.Contains(flat, url) || !strings.Contains(flat, "ENDVALUE") {
		t.Fatalf("value cut instead of wrapped:\n%s", f)
	}
	r.send("\x03")
	r.finish()
}

func TestAddWebsiteAndQuit(t *testing.T) {
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "hello world") }))
	defer web.Close()
	addr := strings.TrimPrefix(web.URL, "http://")
	p := aliveCfg(t, "# my config\nTELEGRAM_TOKEN=1:a\nTELEGRAM_CHAT_ID=5\n")
	pre, _, _ := strings.Cut(read(t, p), "# my config")
	r := start(t, &App{Path: p, Size: sized})
	r.wait("Last result")
	openAdd(r, kHTTP)
	r.send(web.URL + "\rImmich Fotos ä\r\r\r") // URL, name, status as it is, text empty
	r.wait("The check works. Save adds it.")
	has(t, r.frame(), "✓ Immich Fotos ä: web 200, ")
	if got := read(t, p); strings.Contains(got, "HTTP_") {
		t.Fatalf("saved before Save: %q", got)
	}
	r.send("\r")
	r.wait("Added Immich Fotos ä.")
	want := pre + "# my config\nTELEGRAM_TOKEN=1:a\nTELEGRAM_CHAT_ID=5\nHTTP_IMMICH_FOTOS_AE=" + web.URL + ` name="Immich Fotos ä" mode=lenient` + "\n"
	if got := read(t, p); got != want {
		t.Fatalf("%q", got)
	}
	if got := read(t, p+".bak"); !strings.Contains(got, "# my config") || strings.Contains(got, "HTTP_") {
		t.Fatalf("bak %q", got)
	}
	r.send("x") // any key: back to the list
	r.wait("Last result")
	r.send("a")
	r.wait("What do you want to watch?")
	r.send("jj\r")
	r.wait("Page must contain")
	r.send(web.URL + "/x\r\r\x1b[C\rhello\r") // 2xx only, the page must say hello
	r.wait("The check works.")
	r.send("\r")
	r.wait("Added " + addr + "/x.")
	key := "HTTP_" + strings.NewReplacer(".", "_", ":", "_").Replace(addr) + "_X="
	if got := read(t, p); !strings.HasSuffix(got, key+web.URL+`/x name="`+addr+`/x" mode=strict contains="hello"`+"\n") {
		t.Fatalf("%q", got)
	}
	r.send("x")
	r.wait("Last result")
	r.send("q") // q asks, Enter on Quit leaves
	r.wait("Quit little-wd?")
	r.send("\r")
	r.finish()
}

// A failed probe may be saved, but only by the button that says so; Back leaves the file alone.
func TestAddFailedProbeCanBeSavedAnyway(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close() // nothing listens there now
	p := aliveCfg(t, "TCP_A=h:1\n")
	orig := read(t, p)
	r := start(t, &App{Path: p, Size: sized})
	openAdd(r, kTCP)
	r.send(addr + "\r\r\r")
	r.wait("1 of 1 failed.")
	has(t, r.frame(), "✗ "+addr+": connection refused", "[ Back ]  [ Save anyway ]  [ Discard ]", "Go Back to correct it")
	r.send("\r") // the focus is on Back: nothing is saved
	r.wait("Ports")
	if read(t, p) != orig {
		t.Fatalf("config changed:\n%s", read(t, p))
	}
	r.send("\r\r\r") // Check again (focus on the address after Back: three Enters reach Check)
	r.wait("1 of 1 failed.")
	r.send("\t\r")
	r.wait("Added " + addr + ".")
	if got := read(t, p); !strings.Contains(got, "\nTCP_127_0_0_1_") || !strings.Contains(got, "name=\""+addr+"\"") {
		t.Fatalf("%q", got)
	}
	r.send("\x03")
	r.finish()
}

// Discard writes nothing, neither after a good nor after a failed probe.
func TestAddDiscardWritesNothing(t *testing.T) {
	addr, _ := listener(t)
	p := aliveCfg(t, "TCP_A=h:1\n")
	orig := read(t, p)
	r := start(t, &App{Path: p, Size: sized})
	openAdd(r, kTCP)
	r.send(addr + "\r\r\r")
	r.wait("The check works.")
	r.send("\x1b[D\r") // Discard (Left from Save wraps to the last button)
	r.wait("Last result")
	if read(t, p) != orig {
		t.Fatalf("config changed:\n%s", read(t, p))
	}
	if _, err := os.Stat(p + ".bak"); err == nil {
		t.Fatal("a backup means a write")
	}
	r.send("\x03")
	r.finish()
}

// One check of each kind through the mask gives the line the config documents.
func TestAddEachKind(t *testing.T) {
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "hello") }))
	defer web.Close()
	addr, port := listener(t)
	_, p2 := listener(t)
	ping := checks.NewPing("lo", "", "127.0.0.1", 3*time.Second).Run(context.Background())
	for _, c := range []struct {
		name string
		kind int
		keys string // typed in the mask, then Enter on the last field runs the probe
		want []string
	}{
		{"host with ping and ports", kHost, "127.0.0.1\rNAS\r\r" + port + ", " + p2 + "\r",
			[]string{"PING_NAS=127.0.0.1 name=\"NAS\"", "TCP_NAS_" + port + "=127.0.0.1:" + port + ` name="NAS ` + port + `"`, "TCP_NAS_" + p2 + "="}},
		{"host alive via port", kHost, "127.0.0.1\r\r \r" + port + "\r\r",
			[]string{"HOST_127_0_0_1=127.0.0.1:" + port + ` name="127.0.0.1"`}},
		{"tcp shorthand", kTCP, addr + "\r\r\r", []string{"TCP_127_0_0_1_" + port + "=" + addr + " name=\"" + addr + "\""}},
		{"http contains", kHTTP, web.URL + "\rShop\r\x1b[C\rhello\r", []string{"HTTP_SHOP=" + web.URL + ` name="Shop" mode=strict contains="hello"`}},
	} {
		if strings.Contains(c.name, "ping") && ping.Detail == checks.PingNotAllowed {
			t.Logf("%s: left out, ping is not allowed here", c.name)
			continue
		}
		p := aliveCfg(t, "")
		r := start(t, &App{Path: p, Size: sized})
		openAdd(r, c.kind)
		r.send(c.keys)
		r.wait("Save ")
		r.send("\r")
		r.wait("Saved.")
		got := read(t, p)
		for _, w := range c.want {
			if !strings.Contains(got, "\n"+w) {
				t.Errorf("%s: missing %q in\n%s", c.name, w, got)
			}
		}
		r.send("x")
		r.send("\x03")
		r.finish()
	}
}

// A mistake puts the cursor in the field that is wrong; an empty address is a mistake too.
func TestAddErrorFocus(t *testing.T) {
	web := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer web.Close()
	p := newCfg(t, "TCP_A=h:1\n")
	r := start(t, &App{Path: p, Size: sized})
	openAdd(r, kHost)
	r.send("127.0.0.1\r\r\rabc\r") // TCP ports: abc
	r.wait("Error: TCP ports: port \"abc\"")
	r.send("d") // typed where the mistake is
	r.wait("abcd")
	r.send("\x1b[A\x1b[A\x1b[A" + strings.Repeat("\x7f", 12)) // up to Address (the hidden Up port is skipped), empty it
	r.send("\r\r\r\r")
	r.wait("Error: Address: type an IP address")
	r.send("host:22\r\r\r\r") // a port in the Host mask belongs in TCP ports
	r.wait("no port in the address: ports go in the TCP ports field")
	r.send("\x1b")
	r.wait("Last result")
	r.send("a")
	r.wait("What do you want to watch?")
	r.send("jj\r")
	r.wait("Page must contain")
	r.send("ftp://x\r\r\r\r")
	r.wait("Error: URL: a web address starts with http://")
	r.send("\x1b[A\x1b[A\x1b[A\x1b[A" + strings.Repeat("\x7f", 7) + web.URL + "\r\r\r\r")
	r.wait("The check works.")
	if read(t, p) != "TCP_A=h:1\n" {
		t.Fatal("config changed")
	}
	r.send("\x03")
	r.finish()
}

func TestRemoveCheck(t *testing.T) {
	p := aliveCfg(t, "# keep\nHTTP_A=http://a.example/\nTCP_B=h:1\n")
	pre, _, _ := strings.Cut(read(t, p), "# keep")
	r := start(t, &App{Path: p})
	r.wait("Services")
	r.send("jjjjjd") // cpu, memory, disk, temperature, a, b
	r.wait("Remove b?")
	r.send("n")
	r.waitNot("Remove b?")
	r.send("d")
	r.wait("Remove b?")
	r.send("jJ") // j moves in the list: it must not answer yes here
	time.Sleep(100 * time.Millisecond)
	if has(t, r.frame(), "Remove b?"); !strings.Contains(read(t, p), "TCP_B") {
		t.Fatal("j removed the check")
	}
	r.send("y")
	r.wait("applies it within 1m")
	if got := read(t, p); got != pre+"# keep\nHTTP_A=http://a.example/\n" {
		t.Fatalf("%q", got)
	}
	r.send("x")
	r.send("\x03")
	r.finish()
}

// A check the config no longer names leaves the list, the header and the pane at once, although
// the state file still holds it until the daemon's next round; the state file is not touched.
// On a host line d removes all of its checks, after listing them.
func TestRemovedCheckLeavesAtOnce(t *testing.T) {
	sf := writeState(t,
		ent{"http", "photos", "FAIL", "HTTP 502", 3, time.Now().Add(-time.Hour), time.Time{}},
		ent{"tcp", "dns", "OK", "open", 0, time.Time{}, time.Time{}},
		ent{"tcp", "ssh", "OK", "open", 0, time.Time{}, time.Time{}},
		ent{"tcp", "web", "OK", "open", 0, time.Time{}, time.Time{}})
	state.Beat(sf, time.Now())
	before := read(t, sf)
	p := newCfg(t, "STATE_FILE="+sf+"\nHTTP_PHOTOS=http://p.example/\nTCP_DNS=nas:53\nTCP_SSH=nas:22\nTCP_WEB=nas:80\n")
	r := start(t, &App{Path: p, Size: func() (int, int) { return 130, 30 }})
	r.wait("1 FAIL")
	r.send("jjjjd") // cpu, memory, disk, temperature, then the host line nas (3 checks)
	r.wait("Remove all 3 checks of nas?")
	has(t, flat(r.frame()), "dns, ssh, web.")
	r.send("\r") // a host starts on Cancel too
	r.waitNot("Remove all 3 checks of nas?")
	if has(t, r.frame(), "Last result"); !strings.Contains(read(t, p), "TCP_DNS") {
		t.Fatal("Enter on the fresh dialog removed the host")
	}
	r.send("d")
	r.wait("Remove all 3 checks of nas?")
	r.send("y")
	r.wait("Removed 3 checks of nas.")
	if got := read(t, p); strings.Contains(got, "TCP_") || !strings.Contains(got, "HTTP_PHOTOS") {
		t.Fatalf("%q", got)
	}
	r.send("x")
	r.waitNot("Removed 3 checks")
	lacks(t, r.frame(), "dns", "ssh", "web", "nas")
	r.send("jjjjd") // photos, the last one
	r.wait("Remove photos?")
	r.send("y")
	r.wait("Removed photos.")
	r.send("x")
	r.waitNot("Removed photos.")
	f := r.frame()
	lacks(t, f, "photos", "FAIL", "HTTP 502") // the header no longer counts it
	has(t, rows(f)[0], "no results yet")
	if read(t, sf) != before {
		t.Fatal("the state file was touched")
	}
	r.send("\x03")
	r.finish()
}

func TestDeadman(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hits.Add(1); w.Write([]byte("OK")) }))
	defer srv.Close()
	p := aliveCfg(t, "TELEGRAM_TOKEN=1:a\n")
	r := start(t, &App{Path: p, Size: sized})
	r.send("mj\r") // menu, Dead-man's switch
	r.wait("[ Save ]")
	check80(t, r.frame())
	r.send(srv.URL + "/ping\r\r")
	r.wait("Saved")
	if hits.Load() != 1 || !strings.Contains(r.frame(), "Ping OK") || !strings.Contains(read(t, p), "DEADMAN_URL="+srv.URL+"/ping\n") {
		t.Fatal(hits.Load(), r.frame())
	}
	r.send("x") // back to the list; open it again: "off" switches it off
	r.wait("Last result")
	r.send("mj")
	r.wait("every 2m")
	r.send("\r")
	r.wait("[ Save ]")
	r.send("off\r\r")
	r.wait("Dead-man's switch off")
	if strings.Contains(read(t, p), "DEADMAN") {
		t.Fatal(read(t, p))
	}
	r.send("\x03")
	r.finish()
}

func TestTelegramFirstRun(t *testing.T) {
	const tok = "123456:SECRETTOKEN"
	f, srv := testfake.Start(tok)
	defer srv.Close()
	f.Set(func(f *testfake.Telegram) { f.Webhook = "https://example.org/hook" })
	p := etcPath(t)
	r := start(t, &App{Path: p, APIURL: srv.URL, PollWindow: 5 * time.Second})
	r.welcomeToTelegram()
	r.wait("Bot token")
	r.send(tok + "\r")
	if strings.Contains(r.frame(), tok) {
		t.Fatal("token on screen")
	}
	r.wait("Delete the webhook now?")
	r.send("y")
	r.wait("waiting until ")
	_, rest, _ := strings.Cut(r.frame(), "/start ")
	f.AddMessage(777, "/start "+rest[:6])
	r.wait("Saved")
	if strings.Contains(r.out.String(), tok) {
		t.Fatal("token printed")
	}
	cfg := read(t, p)
	if !strings.Contains(cfg, "TELEGRAM_TOKEN="+tok+"\n") || !strings.Contains(cfg, "TELEGRAM_CHAT_ID=777\n") {
		t.Fatal(cfg)
	}
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o660 {
		t.Fatal(st.Mode())
	}
	r.send("x")
	r.wait("Last result")
	r.send("\x03")
	r.finish()
}

// A token Telegram refuses, or a Telegram that cannot be reached, is said in the form: the
// token field has the focus again, so what is typed or pasted next is input, never a list key.
func TestTelegramFailureStaysInTheForm(t *testing.T) {
	const tok, wrong = "123456:SECRETTOKEN", "654321:adeqm"
	_, srv := testfake.Start(tok)
	defer srv.Close()
	p := etcPath(t)
	r := start(t, &App{Path: p, APIURL: srv.URL, PollWindow: time.Minute, Size: sized})
	r.welcomeToTelegram()
	r.wait("Bot token")
	r.send(wrong + "\r")
	r.wait("Telegram does not accept this token")
	f := r.frame()
	check80(t, f)
	has(t, f, "Telegram setup", "Bot token", "[ Continue ]  [ Cancel ]", "The input is hidden")
	lacks(t, f, "Any key back", "Failed:", "getMe", "401", "What do you want to watch?", "Last result")
	r.send(tok + "\r") // a d e m q are list keys: here they are part of the token
	r.wait("/start ")
	lacks(t, r.out.String(), tok, wrong)
	r.send("\x1b")
	r.wait("Cancelled")
	r.send("x\x03")
	r.finish()
	if _, err := os.Stat(p); err == nil {
		t.Fatal("wrote config")
	}
}

func TestTelegramUnreachableIsSaidInTheForm(t *testing.T) {
	r := start(t, &App{Path: etcPath(t), APIURL: "http://127.0.0.1:1", PollWindow: time.Minute, Size: sized})
	r.welcomeToTelegram()
	r.wait("Bot token")
	r.send("123456:SECRETTOKEN\r")
	r.wait("Telegram is not reachable")
	f := r.frame()
	check80(t, f)
	has(t, f, "Bot token", "[ Continue ]  [ Cancel ]")
	lacks(t, f, "does not accept", "Any key back", "SECRETTOKEN")
	lacks(t, r.out.String(), "SECRETTOKEN")
	r.send("\x1b\x03")
	r.finish()
}

func TestTelegramEscCancels(t *testing.T) {
	f, srv := testfake.Start("1:a")
	_ = f
	defer srv.Close()
	p := filepath.Join(t.TempDir(), "lw.env")
	r := start(t, &App{Path: p, APIURL: srv.URL, PollWindow: time.Minute})
	r.welcomeToTelegram()
	r.send("1:a\r")
	r.wait("Esc cancel")
	r.send("\x1b")
	r.wait("Cancelled")
	if _, err := os.Stat(p); err == nil {
		t.Fatal("wrote config")
	}
	r.send("x")
	r.send("\x03")
	r.finish()
}

func TestRestoreOnPanicAndCancel(t *testing.T) {
	var out syncBuf
	var restored atomic.Bool
	a := &App{Path: newCfg(t, ""), Size: func() (int, int) { panic("boom") },
		Setup: func() (func(), error) { return func() { restored.Store(true) }, nil }}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("no panic")
			}
		}()
		a.Loop(context.Background(), strings.NewReader(""), &out)
	}()
	if !restored.Load() || !strings.HasSuffix(out.String(), "\x1b[?1049l") {
		t.Fatal("not restored after panic")
	}
	// context cancel (SIGTERM path)
	pr, pw := io.Pipe()
	defer pw.Close()
	restored.Store(false)
	ctx, cancel := context.WithCancel(context.Background())
	a.Size = nil
	errc := make(chan error, 1)
	go func() { errc <- a.Loop(ctx, pr, &out) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	if err := <-errc; err != nil || !restored.Load() {
		t.Fatal(err, restored.Load())
	}
}

func TestSmallTerminal(t *testing.T) {
	for _, sz := range [][2]int{{20, 5}, {1, 1}, {10, 3}, {200, 60}, {80, 8}} {
		r := start(t, &App{Path: fixture(t), Size: func() (int, int) { return sz[0], sz[1] }})
		for i := 0; i < 400 && r.raw() == ""; i++ {
			time.Sleep(10 * time.Millisecond)
		}
		rs := rows(r.frame())
		if len(rs) != sz[1] {
			t.Fatalf("%v: %d rows", sz, len(rs))
		}
		for _, row := range rs {
			if len([]rune(row)) != sz[0] {
				t.Fatalf("%v: row %q", sz, row)
			}
		}
		r.send("\r")
		r.send("\r")
		r.send("\x1b")
		r.send("jj\r")
		r.send("?")
		r.send("\x03")
		r.finish()
	}
}

func TestLargeTerminalFillsWindow(t *testing.T) {
	r := start(t, &App{Path: fixture(t), Size: func() (int, int) { return 120, 40 }})
	r.wait("Last result")
	rs := checkSize(t, r.frame(), 120, 40)
	lw, _ := splitW(120)
	for y := 1; y <= 36; y++ { // the list and the pane use the whole height, 36 rows between the header and the hints
		if col(rs[y], lw) != "│" {
			t.Fatalf("row %d: no separator at %d: %q", y, lw, rs[y])
		}
	}
	has(t, rs[39], "↑↓ move", "q quit")
	r.send("\x03")
	r.finish()
}

// Esc while the probe runs goes back to the fields; nothing was saved.
func TestEscDuringProbeSavesNothing(t *testing.T) {
	started := make(chan struct{}, 1)
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		<-r.Context().Done()
	}))
	defer web.Close()
	orig := "TELEGRAM_TOKEN=1:a\nTELEGRAM_CHAT_ID=5\n"
	p := newCfg(t, orig)
	r := start(t, &App{Path: p, Size: sized})
	openAdd(r, kHTTP)
	r.send(web.URL + "\r\r\r\r")
	<-started
	r.wait("Checking ...")
	r.send("x\r") // ignored while the check runs
	r.send("\x1b")
	r.wait("Page must contain")
	has(t, r.frame(), "[ Check ]")
	if got := read(t, p); got != orig {
		t.Fatalf("config %q", got)
	}
	r.send("\x03")
	r.finish()
}

func TestStatusScreenStripsControlCharacters(t *testing.T) {
	dir := t.TempDir()
	sf := filepath.Join(dir, "state.json")
	os.WriteFile(sf, []byte(`{"version":1,"checks":{"http:a":{"name":"a\u001b[2J","type":"http","reported":"OK","since":"2026-11-01T10:00:00Z","value":"v\u001b[2J\u009b31m"}}}`), 0o600)
	r := start(t, &App{Path: newCfg(t, "STATE_FILE="+sf+"\nHTTP_A=http://a/\n")})
	r.wait("Services")
	r.send("jjjj\r")
	r.wait("Type")
	if f := r.raw(); strings.Contains(f, "\x1b[2J") || strings.Contains(f, "\u009b") {
		t.Fatalf("%q", f)
	}
	r.send("\x03")
	r.finish()
}

func skipRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores file modes")
	}
}

const wantGroup = "needs group little-wd: sudo usermod -aG little-wd alice,"

func TestExploreModeWhenConfigUnreadable(t *testing.T) {
	skipRoot(t)
	p := newCfg(t, "TELEGRAM_TOKEN=1:SECRET\nTELEGRAM_CHAT_ID=5\n")
	os.Chmod(p, 0)
	t.Cleanup(func() { os.Chmod(p, 0o600) })
	r := start(t, &App{Path: p})
	r.wait("Last result")
	r.send("a") // every changing action says the same
	r.wait(wantGroup)
	r.send("x")
	r.wait("Last result")
	r.send("m")
	r.wait("Notifications")
	for i := 0; i < 3; i++ { // Telegram, Dead-man's switch, Settings
		r.send("\r")
		r.wait(wantGroup)
		r.send("xm")
		r.wait("Notifications")
		r.send(strings.Repeat("j", i+1))
	}
	r.send("\x1b") // Esc closes the menu, the list stays
	r.wait("Last result")
	if strings.Contains(r.out.String(), "SECRET") {
		t.Fatal("config content shown")
	}
	r.send("\x03")
	r.finish()
	if _, err := os.Stat(p + ".bak"); err == nil {
		t.Fatal("wrote")
	}
}

func TestReadOnlyModeWhenDirNotWritable(t *testing.T) {
	skipRoot(t)
	sf := writeState(t, ent{"tcp", "b", "OK", "open", 0, time.Time{}, time.Time{}})
	p := newCfg(t, "STATE_FILE="+sf+"\nTCP_B=h:1\n")
	dir := filepath.Dir(p)
	os.Chmod(dir, 0o500)
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	r := start(t, &App{Path: p})
	r.wait("Services") // the list works
	r.send("jjjjd")    // cpu, memory, disk, temperature, b
	r.wait(wantGroup)
	r.send("x")
	r.send("\x03")
	r.finish()
	if read(t, p) != "STATE_FILE="+sf+"\nTCP_B=h:1\n" {
		t.Fatal("config changed")
	}
}

// Existing lines keep their options; names with blanks show in the remove list.
func TestAddKeepsOtherLines(t *testing.T) {
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `{"s":"hello"}`) }))
	defer web.Close()
	older := `HTTP_IMMICH=http://192.0.2.9:2283 name="Immich Fotos" mode=lenient future=1`
	p := aliveCfg(t, "TELEGRAM_TOKEN=1:a\nTELEGRAM_CHAT_ID=5\n"+older+"\nHTTP_OLD="+web.URL+" contains=hello\n")
	r := start(t, &App{Path: p, Size: sized})
	r.wait("Last result")
	openAdd(r, kHTTP)
	r.send(web.URL + "\rmy web\r\r\r")
	r.wait("Save adds it.")
	has(t, flat(r.frame()), "is already watched as") // HTTP_OLD has this address: the focus is on Back
	r.send("\x1b[D\r")                               // Save
	r.wait("Added my web.")
	got := read(t, p)
	if !strings.Contains(got, "\n"+older+"\n") || !strings.Contains(got, "\nHTTP_OLD="+web.URL+" contains=hello\n") || !strings.HasSuffix(got, "HTTP_MY_WEB="+web.URL+` name="my web" mode=lenient`+"\n") {
		t.Fatalf("%q", got)
	}
	r.send("x")
	r.wait("Immich Fotos")
	has(t, r.frame(), "my web", "old")
	r.send("\x03")
	r.finish()
}

// Edit opens the mask filled in. The same name keeps the key, so the history stays; a new name is a new
// check in the old one's place; a line with an option the mask cannot show is left to the file.
func TestEditCheck(t *testing.T) {
	_, port := listener(t)
	_, port2 := listener(t)
	for _, c := range []struct {
		name, line string
		keys       string
		wait       string // on screen before Save, or the refusal
		want       string // the config line(s) afterwards
	}{
		{"same name keeps the key", `TCP_NAS_SSH=127.0.0.1:1 name="NAS ssh"`, "\x1b[A\x7f" + port + "\r\r", "Save changes it.",
			`TCP_NAS_SSH=127.0.0.1:` + port + ` name="NAS ssh"` + "\nPING_Z=127.0.0.1\n"},
		{"new name is a new check", `TCP_NAS_SSH=127.0.0.1:` + port2 + ` name="NAS ssh"`, strings.Repeat("\x7f", 7) + "NAS shell\r", "New name, so a new check: the history of NAS ssh is removed.",
			`TCP_NAS_SHELL=127.0.0.1:` + port2 + ` name="NAS shell"` + "\nPING_Z=127.0.0.1\n"},
		{"unknown option stays in the file", `TCP_NAS_SSH=127.0.0.1:1 name="NAS ssh" future=1`, "", "cannot show this line without losing part of it",
			`TCP_NAS_SSH=127.0.0.1:1 name="NAS ssh" future=1` + "\nPING_Z=127.0.0.1\n"},
	} {
		sf := writeState(t, ent{"tcp", "nas_ssh", "OK", "port open", 0, time.Time{}, time.Time{}}, ent{"ping", "z", "OK", "ping answers", 0, time.Time{}, time.Time{}})
		state.Beat(sf, time.Now())
		p := newCfg(t, "STATE_FILE="+sf+"\n"+c.line+"\nPING_Z=127.0.0.1\n")
		orig := read(t, p)
		r := start(t, &App{Path: p, Size: sized})
		r.wait("NAS ssh") // the name from the config, not the one the state file still holds
		r.send("jjjjje")  // cpu, memory, disk, temperature, the host, nas_ssh
		if c.keys == "" { // refused: the file is not touched, the message names it
			r.wait(c.wait)
			has(t, r.frame(), "Edit TCP_NAS_SSH in "+p+" instead.")
			r.send("x")
			r.wait("Last result")
			if read(t, p) != orig {
				t.Errorf("%s: file changed:\n%s", c.name, read(t, p))
			}
			if _, err := os.Stat(p + ".bak"); err == nil {
				t.Errorf("%s: a backup means a write", c.name)
			}
			r.send("\x03")
			r.finish()
			continue
		}
		r.wait("nothing changes until Save")
		has(t, r.frame(), "Ports     ", "127.0.0.1", "A new name makes a new check")
		r.send(c.keys)
		r.wait(c.wait)
		if read(t, p) != orig {
			t.Errorf("%s: written before Save", c.name)
		}
		r.send("\r")
		r.wait("Changed")
		if got := read(t, p); !strings.HasSuffix(got, c.want) || strings.Count(got, "TCP_") != 1 {
			t.Errorf("%s: got\n%s", c.name, got)
		}
		r.send("x") // back to the list
		r.wait("Last result")
		r.send("\x03")
		r.finish()
	}
}

func TestListUnknownMark(t *testing.T) {
	for _, withState := range []bool{true, false} {
		sf := filepath.Join(t.TempDir(), "none.json")
		if withState {
			sf = writeState(t, ent{"tcp", "b", "OK", "open", 0, time.Time{}, time.Time{}})
			state.Beat(sf, time.Now())
		}
		p := newCfg(t, "STATE_FILE="+sf+"\nTCP_B=h:1\nTCP_NEW=h:2\n")
		r := start(t, &App{Path: p})
		r.wait("new") // a check the daemon has no result for yet is listed all the same
		var b, n string
		for _, row := range rows(r.frame()) {
			if strings.Contains(row, " b ") {
				b = row
			}
			if strings.Contains(row, " new ") {
				n = row
			}
		}
		if withState && (!strings.Contains(b, "OK") || !strings.Contains(n, "checking")) {
			t.Fatalf("%q\n%q", b, n)
		}
		if !withState && (strings.Contains(b, "OK") || strings.Contains(n, "checking")) { // no state: no word to show
			t.Fatalf("%q\n%q", b, n)
		}
		r.send("\x03")
		r.finish()
	}
}

func TestDetailsHelp80(t *testing.T) { // the details of a failing check with its "what to do"
	cfg := fixture(t)
	sf := cfgValue(t, cfg, "STATE_FILE")
	b, err := os.ReadFile(sf)
	if err != nil {
		t.Fatal(err)
	}
	help := checks.Help(checks.KindRefused)
	b = []byte(strings.Replace(string(b), `"name":"photos",`, `"name":"photos","help":`+strconv.Quote(help)+`,`, 1))
	if err := os.WriteFile(sf, b, 0o600); err != nil {
		t.Fatal(err)
	}
	r := start(t, &App{Path: cfg, Size: sized})
	r.send("jjjjjj\r")
	r.wait("What to do")
	f := r.frame()
	rs := check80(t, f)
	has(t, f, "connection refused", "Maybe the service is stopped, or it listens", "last message")
	has(t, rs[23], "Esc back")
	has(t, r.raw(), "1;38;5;80;48;5;234mWhat to do")
	r.send("\x1b")
	r.wait("Enter details")
	r.send("\x03")
	r.finish()
}

// cfgValue is the value of key in the config file at p.
func cfgValue(t *testing.T, p, key string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, key+"="); ok {
			return v
		}
	}
	t.Fatalf("%s not in %s", key, p)
	return ""
}

// TestMain points RUNTIME_DIRECTORY at a directory that does not exist, so no test depends on
// (or writes to) the /run/little-watchdog of the host it runs on, and the default state file
// at a temp path, so none reads the /var/lib/little-watchdog of the host.
func TestMain(m *testing.M) {
	d, err := os.MkdirTemp("", "lw-run-")
	if err != nil {
		panic(err)
	}
	os.Setenv("RUNTIME_DIRECTORY", filepath.Join(d, "run"))
	config.DefaultStateFile = filepath.Join(d, "default-state.json") // never the host's /var/lib/little-watchdog
	code := m.Run()
	os.RemoveAll(d)
	os.Exit(code)
}

// headless is a model without the loop: keys go in by hand, posted work lands in m.ev.
func headless(t *testing.T, p string) *model {
	t.Helper()
	f, err := config.OpenFile(p)
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	a := &App{Path: p, Size: sized, Getenv: env("TERM", "xterm-256color", "LANG", "C.UTF-8")}
	m := &model{a: a, ctx: ctx, th: newTheme(a.getenv()), file: f, mode: modeFull, ev: make(chan func(*model), 16), done: make(chan struct{})}
	m.refresh()
	return m
}

func (m *model) type_(s string) {
	for _, k := range Decode([]byte(s)) {
		m.key(k)
	}
}

func (m *model) next(t *testing.T) func(*model) {
	t.Helper()
	select {
	case fn := <-m.ev:
		return fn
	case <-time.After(5 * time.Second):
		t.Fatal("no posted result")
		return nil
	}
}

// A result of a probe that Esc abandoned must not reach the next probe's plan.
func TestLateProbeResultIsDropped(t *testing.T) {
	_, port := listener(t)
	_, p2 := listener(t)
	m := headless(t, aliveCfg(t, ""))
	m.type_("a\r") // Add check: the host mask (first kind)
	m.type_("127.0.0.1\rNAS\r\r" + port + "\r")
	late := m.next(t) // the first probe is done; its result is held back
	m.type_("\x1b")   // Esc: back to the fields
	m.form.idx = 4    // the ports field
	m.type_("," + p2 + "\r\r")
	if m.form == nil || m.form.phase != phBusy {
		t.Fatalf("second probe not running: %+v", m.form)
	}
	late(m) // the old result arrives after the new probe started
	if m.form.phase != phBusy {
		t.Fatalf("old result was taken: phase %d", m.form.phase)
	}
	m.next(t)(m)
	if m.form.phase != phResult || len(m.form.mk.lines) != len(m.form.mk.pl.items) {
		t.Fatalf("result: phase %d, %d lines for %d checks", m.form.phase, len(m.form.mk.lines), len(m.form.mk.pl.items))
	}
	if s := strings.Join(m.form.mk.lines, "\n"); strings.Contains(s, "canceled") {
		t.Errorf("old result shown:\n%s", s)
	}
}
