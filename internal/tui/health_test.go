// SPDX-FileCopyrightText: the little-watchdog contributors
// SPDX-License-Identifier: MIT

package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DockSeed/little-watchdog/internal/checks"
	"github.com/DockSeed/little-watchdog/internal/config"
	"github.com/DockSeed/little-watchdog/internal/state"
	"github.com/DockSeed/little-watchdog/internal/testfake"
)

// withTG adds a telegram object to a state file.
func withTG(t *testing.T, sf, tg string) {
	t.Helper()
	b, _ := os.ReadFile(sf)
	s := strings.TrimSuffix(string(b), "}") + `,"telegram":` + tg + "}"
	os.WriteFile(sf, []byte(s), 0o600)
}

func hm(t time.Time) string { return t.Local().Format("15:04") }

// hasAt wants the clock time now+d in row; the minute may have turned since the fixture was written.
func hasAt(t *testing.T, row string, d time.Duration) {
	t.Helper()
	if a, b := hm(time.Now().Add(d)), hm(time.Now().Add(d-5*time.Second)); !strings.Contains(row, a) && !strings.Contains(row, b) {
		t.Fatalf("missing %s in %q", a, row)
	}
}

func TestTelegramMenuValue(t *testing.T) {
	ago := time.Now().Add(-90 * time.Minute)
	ts := ago.UTC().Format(time.RFC3339)
	freshT := time.Now().Add(-5 * time.Minute)
	fresh := freshT.UTC().Format(time.RFC3339)
	cases := []struct {
		name, tg, pending, cfg, want string
		beat                         bool
		pair                         bool
	}{
		{"no token", "", "", "", "off: alarms show here and in the journal", true, false},
		{"half", "", "", "TELEGRAM_TOKEN=1:a\n", "token set, chat not paired: no messages are sent", true, false},
		{"pairing", "", "", "TELEGRAM_TOKEN=1:a\nTELEGRAM_CHAT_ID=5\n", "pairing in progress", true, true},
		{"stale", "", "", "TELEGRAM_TOKEN=1:a\nTELEGRAM_CHAT_ID=5\n", "linked, service not running", false, false},
		{"waiting", `{"err":"timeout","err_since":"` + ts + `"}`, `,"pending":["a","b"]`, "TELEGRAM_TOKEN=1:a\nTELEGRAM_CHAT_ID=5\n", "2 waiting: not reachable since " + hm(ago), true, false},
		{"failed", `{"err":"timeout","err_since":"` + ts + `","err_at":"` + fresh + `"}`, "", "TELEGRAM_TOKEN=1:a\nTELEGRAM_CHAT_ID=5\n", "last send failed " + hm(freshT), true, false},
		{"old failure, nothing waits", `{"err":"timeout","err_since":"` + ts + `"}`, "", "TELEGRAM_TOKEN=1:a\nTELEGRAM_CHAT_ID=5\n", "linked, a send failed " + hm(ago) + ", none since", true, false},
		{"old failure after a message", `{"err":"timeout","err_since":"` + ts + `","last_ok_at":"` + ts + `"}`, "", "TELEGRAM_TOKEN=1:a\nTELEGRAM_CHAT_ID=5\n", "last message " + hm(ago) + "; a send failed " + hm(ago), true, false},
		{"ok", `{"last_ok_at":"` + ts + `"}`, "", "TELEGRAM_TOKEN=1:a\nTELEGRAM_CHAT_ID=5\n", "linked, last message " + hm(ago), true, false},
		{"nothing", "", "", "TELEGRAM_TOKEN=1:a\nTELEGRAM_CHAT_ID=5\n", "linked, nothing sent yet", true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sf := writeState(t, ent{"tcp", "b", "OK", "open", 0, time.Time{}, time.Time{}})
			if c.pending != "" {
				b, _ := os.ReadFile(sf)
				os.WriteFile(sf, []byte(strings.Replace(string(b), `"last_run"`, `"x":1`+c.pending+`,"last_run"`, 1)), 0o600)
			}
			if c.tg != "" {
				withTG(t, sf, c.tg)
			}
			if c.beat {
				state.Beat(sf, time.Now())
			} else {
				state.Beat(sf, time.Now().Add(-time.Hour))
			}
			p := newCfg(t, "STATE_FILE="+sf+"\nTCP_B=h:1\n"+c.cfg)
			if c.pair {
				config.MarkPairing(p)
			}
			r := start(t, &App{Path: p, Size: sized})
			r.wait("Last result")
			r.send("m")
			r.wait(c.want)
			r.send("\x03")
			r.finish()
		})
	}
}

// sysOff switches the four machine checks off: the fixtures give no state for them, and a
// check without a result shows "checking", which the header counts.
const sysOff = "CPU_MAX_PCT=0\nMEM_MIN_AVAIL_PCT=0\nDISK_MIN_FREE_PCT=0\nTEMP_MAX_C=0\n"

func TestHeaderHealth(t *testing.T) {
	mk := func(rep string, tg string) *rig {
		sf := writeState(t, ent{"tcp", "b", rep, "open", 0, time.Time{}, time.Time{}})
		if tg != "" {
			withTG(t, sf, tg)
		}
		state.Beat(sf, time.Now())
		return start(t, &App{Path: newCfg(t, "STATE_FILE="+sf+"\nTCP_B=h:1\n"+sysOff+"TELEGRAM_TOKEN=1:a\nTELEGRAM_CHAT_ID=5\n"), Size: sized})
	}
	r := mk("OK", "")
	r.wait("all OK")
	has(t, r.raw(), "1;38;5;114;48;5;234m all OK ")
	rs := check80(t, r.frame())
	has(t, rs[0], "all OK")
	r.send("\x03")
	r.finish()
	// FAIL beats an unreachable Telegram
	e := `{"err":"x","err_since":"` + time.Now().UTC().Format(time.RFC3339) + `"}`
	r = mk("FAIL", e)
	r.wait("1 FAIL")
	lacks(t, check80(t, r.frame())[0], "Telegram not reachable") // the chip counts the FAIL; the bar below still says it
	has(t, r.frame(), "Telegram not reachable since")
	r.send("\x03")
	r.finish()
	r = mk("OK", e)
	r.wait("Telegram not reachable")
	has(t, r.raw(), "1;38;5;203;48;5;234m Telegram not reachable ")
	r.send("\x03")
	r.finish()
}

func TestListShowsSince(t *testing.T) {
	sf := writeState(t, ent{"cpu", "cpu", "OK", "12% (15m avg)", 0, time.Time{}, time.Time{}})
	state.Beat(sf, time.Now())
	r := start(t, &App{Path: newCfg(t, "STATE_FILE="+sf+"\n"), Size: sized})
	r.wait("This machine")
	rs := check80(t, r.frame())
	has(t, rs[1], "State", "Check", "Last result", "Since")
	has(t, rs[3], "OK", "12% (15m avg)")
	hasAt(t, rs[3], -29*time.Second)
	r.send("\x03")
	r.finish()
}

func TestLinkingCountsAsSentMessage(t *testing.T) {
	f, srv := testfake.Start("1:a")
	defer srv.Close()
	p := aliveCfg(t, "TELEGRAM_API_URL="+srv.URL+"\n")
	r := start(t, &App{Path: p, PollWindow: time.Minute, Size: sized})
	r.send("m\r")
	r.wait("Bot token")
	r.send("1:a\r")
	r.wait("waiting until ")
	_, rest, _ := strings.Cut(r.frame(), "/start ")
	f.AddMessage(777, "/start "+rest[:6])
	r.wait("Saved")
	r.send("xm")
	r.wait(fmt.Sprintf("linked, last message %s", hm(time.Now())))
	r.send("\x03")
	r.finish()
}

func TestDeadmanMenuValueAndHeader(t *testing.T) {
	const url = "http://127.0.0.1:9/ping-abcdef123456"
	fp := checks.URLFP(url)
	ago := time.Now().Add(-30 * time.Minute)
	ts := ago.UTC().Format(time.RFC3339)
	cases := []struct {
		name, url, meta, want, header string
		beat                          bool
	}{
		{"off", "", "", "off", "all OK", true},
		{"stale", url, "", "service not running", "service not running", false},
		{"no ping", url, "", "every 2m, no ping yet", "all OK", true},
		{"ok", url, `{"url_fp":"` + fp + `","last_ok_at":"` + ts + `"}`, "every 2m, last ping " + hm(ago), "all OK", true},
		{"failing", url, `{"url_fp":"` + fp + `","err":"HTTP 404","err_since":"` + ts + `"}`, "last ping failed " + hm(ago) + ": HTTP 404", "Dead-man ping failing", true},
		{"other url", url, `{"url_fp":"http://x/…0000","err":"HTTP 404","err_since":"` + ts + `"}`, "every 2m, no ping yet", "all OK", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sf := writeState(t, ent{"tcp", "b", "OK", "open", 0, time.Time{}, time.Time{}})
			if c.meta != "" {
				b, _ := os.ReadFile(sf)
				os.WriteFile(sf, []byte(strings.TrimSuffix(string(b), "}")+`,"deadman":`+c.meta+"}"), 0o600)
			}
			state.Beat(sf, map[bool]time.Time{true: time.Now(), false: time.Now().Add(-time.Hour)}[c.beat])
			cfg := "STATE_FILE=" + sf + "\nTCP_B=h:1\n" + sysOff + "TELEGRAM_TOKEN=1:a\nTELEGRAM_CHAT_ID=5\n"
			if c.url != "" {
				cfg += "DEADMAN_URL=" + c.url + "\n"
			}
			r := start(t, &App{Path: newCfg(t, cfg), Size: sized})
			r.wait("Last result")
			r.send("m")
			r.wait(c.want)
			has(t, check80(t, r.frame())[0], c.header)
			if strings.Contains(r.out.String(), "ping-abcdef123456") {
				t.Fatal("the secret part of the URL was drawn")
			}
			r.send("\x03")
			r.finish()
		})
	}
}

// Telegram off is a way to run: no word about it in the list, the details, the header or the
// hint bar; only the menu says "off". Telegram set up and broken is a fault and stays visible.
// A running service without results yet is starting, not missing.
func TestTelegramOffIsQuietBrokenIsLoud(t *testing.T) {
	sf := writeState(t, ent{"tcp", "b", "OK", "open", 0, time.Time{}, time.Time{}})
	state.Beat(sf, time.Now())
	quiet := []string{"Telegram", "not set up", "No alarms"} // not "no alarms": an off machine check says that about itself
	for _, size := range [][2]int{{80, 24}, {120, 30}} {
		w, h := size[0], size[1]
		r := start(t, &App{Path: newCfg(t, "STATE_FILE="+sf+"\nTCP_B=h:1\n"+sysOff), Size: func() (int, int) { return w, h }})
		r.wait("all OK")
		if w == 80 {
			r.send("\r") // the details of the check, as a view of their own
			r.wait("Details")
		}
		lacks(t, r.frame(), quiet...)
		r.send("\x1bm")
		r.wait("off: alarms show here and in the journal")
		r.send("\x03")
		r.finish()
	}
	broken := "STATE_FILE=" + sf + "\nTCP_B=h:1\n" + sysOff + "TELEGRAM_TOKEN=1:a\n" // token, no chat: not paired
	r := start(t, &App{Path: newCfg(t, broken), Size: func() (int, int) { return 120, 30 }})
	r.wait("Telegram not paired")
	has(t, flat(r.frame()), "Telegram: token set, chat not paired, so no messages are sent.") // the bar says it whatever the cursor is on
	has(t, r.raw(), "1;38;5;220;48;5;234m Telegram not paired ")
	r.send("jjjj") // the machine checks, then b
	r.wait("Type      tcp")
	has(t, r.frame(), "Telegram  chat not paired. m, Telegram pairs it.")
	r.send("\x03")
	r.finish()
	withTG(t, sf, `{"err":"timeout","err_since":"`+time.Now().UTC().Format(time.RFC3339)+`"}`)
	r = start(t, &App{Path: newCfg(t, "STATE_FILE="+sf+"\nTCP_B=h:1\n"+sysOff+"TELEGRAM_TOKEN=1:a\nTELEGRAM_CHAT_ID=5\n"), Size: func() (int, int) { return 120, 30 }})
	r.wait("Telegram not reachable")
	has(t, flat(r.frame()), "Telegram not reachable since")
	r.send("jjjj")
	r.wait("Type      tcp")
	has(t, r.frame(), "Telegram  not reachable since")
	r.send("\x03")
	r.finish()
	r = start(t, &App{Path: aliveCfg(t, "TCP_B=h:1\n"), Size: sized})
	r.wait("no result yet")
	lacks(t, r.frame(), "Is the service running?")
	r.send("\x03")
	r.finish()
}

func TestInvalidConfigShowsTheRealErrorAndAHeaderChip(t *testing.T) {
	p := aliveCfg(t, "TELEGRAM_TOKEN=1:a\nTELEGRAM_CHAT_ID=5\nCPU_MAX_PCT=nonsense\n")
	r := start(t, &App{Path: p, Size: sized})
	r.wait("config invalid")
	rs := check80(t, r.frame())
	has(t, rs[0], "config invalid")
	has(t, rs[1], "Config is invalid: config line 4: CPU_MAX_PCT: invalid value (expected")
	has(t, r.raw(), "1;38;5;203;48;5;234m config invalid ")
	r.send("m")
	r.wait("Fix ")
	has(t, r.frame(), "config line 4: CPU_MAX_PCT")
	r.send("\x03")
	r.finish()
}

func TestDaemonNotRunningBeatsInvalidConfigChip(t *testing.T) {
	sf := writeState(t, ent{"tcp", "b", "OK", "open", 0, time.Time{}, time.Time{}})
	state.Beat(sf, time.Now().Add(-time.Hour))
	r := start(t, &App{Path: newCfg(t, "STATE_FILE="+sf+"\nTCP_B=h:1\n"), Size: sized})
	r.wait("service not running")
	lacks(t, check80(t, r.frame())[0], "config invalid")
	r.send("\x03")
	r.finish()
}

// withKey adds a top-level key to the state file.
func withKey(t *testing.T, sf, key, val string) {
	t.Helper()
	b, _ := os.ReadFile(sf)
	os.WriteFile(sf, []byte(strings.TrimSuffix(string(b), "}")+`,"`+key+`":`+val+"}"), 0o600)
}

func TestConflictIsShownInMenuAndHeader(t *testing.T) {
	for kind, want := range map[string]string{
		"poller":  "another program uses this bot: /status does not work",
		"unknown": "another program uses this bot: /status does not work",
		"webhook": "a webhook is set for this bot: /status does not work",
	} {
		sf := writeState(t, ent{"tcp", "b", "OK", "open", 0, time.Time{}, time.Time{}})
		withKey(t, sf, "updates", `{"conflict":"`+kind+`","since":"`+time.Now().UTC().Format(time.RFC3339)+`"}`)
		state.Beat(sf, time.Now())
		r := start(t, &App{Path: newCfg(t, "STATE_FILE="+sf+"\nTCP_B=h:1\nTELEGRAM_TOKEN=1:a\nTELEGRAM_CHAT_ID=5\n"), Size: sized})
		r.wait("/status not working")
		has(t, check80(t, r.frame())[0], "/status not working")
		has(t, r.raw(), "1;38;5;203;48;5;234m /status not working ")
		r.send("m")
		r.wait("one reader only")
		has(t, r.frame(), "Telegram", want)
		r.send("\x03")
		r.finish()
	}
}

func TestTestMessageOnlyClearsErrorsOlderThanItself(t *testing.T) {
	now := time.Now()
	s := snapshot{pending: 1}
	s.tg = state.Telegram{Err: "timeout", ErrSince: now.Add(-20 * time.Minute), ErrAt: now.Add(-time.Minute)}
	s.linked = now.Add(-10 * time.Minute) // after the first failure, before the latest one
	if s.tgErr() == "" {
		t.Fatal("a failure after the test message must stay")
	}
	s.linked = now
	if s.tgErr() != "" {
		t.Fatal("a test message after the last failure clears it")
	}
	s.linked = time.Time{}
	s.pending, s.tg.ErrAt = 0, now.Add(-2*time.Hour)
	if s.tgErr() != "" || !s.tgOld() {
		t.Fatal("an old error with nothing waiting is no live problem")
	}
}

// Without a readable config there is nothing to filter against: the state's service checks all show.
func TestExploreKeepsServiceChecks(t *testing.T) {
	down := time.Now().Add(-10 * time.Minute)
	sf := writeState(t,
		ent{"http", "photos", "FAIL", "connection refused", 3, down, down},
		ent{"tcp", "dns", "OK", "port open", 0, time.Time{}, time.Time{}})
	old := config.DefaultStateFile
	config.DefaultStateFile = sf
	t.Cleanup(func() { config.DefaultStateFile = old })
	for _, md := range []mode{modeExplore, modeReadOnly, modeFull} {
		m := headless(t, newCfg(t, "STATE_FILE="+sf+"\nHTTP_PHOTOS=http://h/\nTCP_DNS=h:53\n"))
		m.mode, m.cached = md, false
		m.refresh()
		if len(m.snap.es) != 2 || m.snap.bad != 1 || m.snap.ok != 1 {
			t.Errorf("mode %v: %d entries, %d ok, %d bad", md, len(m.snap.es), m.snap.ok, m.snap.bad)
		}
	}
}

// In read-only and explore mode the header keeps the mode and still says how the checks are.
func TestHeaderChipInReadOnlyAndExplore(t *testing.T) {
	down := time.Now().Add(-10 * time.Minute)
	sf := writeState(t, ent{"tcp", "dns", "FAIL", "refused", 3, down, down})
	state.Beat(sf, time.Now())
	old := config.DefaultStateFile
	config.DefaultStateFile = sf
	t.Cleanup(func() { config.DefaultStateFile = old })
	for _, c := range []struct {
		md   mode
		mark string
	}{{modeReadOnly, "read-only"}, {modeExplore, "explore mode, no changes"}} {
		m := headless(t, newCfg(t, "STATE_FILE="+sf+"\nTCP_DNS=h:53\n"))
		m.mode, m.cached = c.md, false
		m.refresh()
		var b strings.Builder
		m.render(&b)
		head := strings.SplitN(sgrRe.ReplaceAllString(strings.TrimPrefix(b.String(), "\x1b[H"), ""), "\r\n", 2)[0]
		if !strings.Contains(head, c.mark) || !strings.Contains(head, "1 FAIL") {
			t.Errorf("mode %v: header %q", c.md, head)
		}
	}
}

// OK with no value is a read error (no verdict), unless it is the CPU warm-up.
func TestOKWithoutValue(t *testing.T) {
	m := headless(t, newCfg(t, ""))
	now := time.Now()
	for _, c := range []struct {
		name string
		e    state.Entry
		word string
		text string // in the details; "" = the usual OK text
	}{
		{"read error", state.Entry{Type: "temp", Reported: checks.OK, NoValue: true, Value: "open /sys/x: no such file"},
			wordChecking, "could not be read. (open /sys/x: no such file)"},
		{"cpu warm-up first value", state.Entry{Type: "cpu", Reported: checks.OK, NoValue: true, Value: "first value at 08:22"}, wordOK, ""},
		{"cpu warm-up average", state.Entry{Type: "cpu", Reported: checks.OK, NoValue: true, Value: "1% (1m of 15m avg)"}, wordOK, ""},
		{"cpu read error", state.Entry{Type: "cpu", Reported: checks.OK, NoValue: true, Value: "open /proc/stat: denied"}, wordChecking, "could not be read"},
		{"normal", state.Entry{Type: "temp", Reported: checks.OK, Value: "33 C"}, wordOK, ""},
	} {
		if w, _ := m.markOf(c.e); w != c.word {
			t.Errorf("%s: word %q, want %q", c.name, w, c.word)
		}
		txt := m.stateText(c.e, now)
		if c.text != "" && !strings.Contains(txt, c.text) {
			t.Errorf("%s: %q lacks %q", c.name, txt, c.text)
		}
		if c.text == "" && !strings.HasPrefix(txt, wordOK+" since") {
			t.Errorf("%s: %q", c.name, txt)
		}
	}
}

func TestHeaderDoesNotCountUnreadAsOK(t *testing.T) {
	sf := filepath.Join(t.TempDir(), "state.json")
	j := fmt.Sprintf(`{"version":1,"checks":{"temp:temperature":{"name":"temperature","type":"temp","reported":"OK","since":%q,"value":"open /sys/x: no such file","no_value":true,"last_run":%q}}}`,
		time.Now().Add(-time.Hour).Format(time.RFC3339), time.Now().Format(time.RFC3339))
	os.WriteFile(sf, []byte(j), 0o600)
	m := headless(t, newCfg(t, "STATE_FILE="+sf+"\nTEMP_MAX_C=80\n"))
	if m.snap.good != 0 {
		t.Errorf("good = %d, want 0 ", m.snap.good)
	}
}
