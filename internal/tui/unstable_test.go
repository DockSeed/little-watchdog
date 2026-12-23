// SPDX-FileCopyrightText: the little-watchdog contributors
// SPDX-License-Identifier: MIT

package tui

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/DockSeed/little-watchdog/internal/checks"
	"github.com/DockSeed/little-watchdog/internal/config"
	"github.com/DockSeed/little-watchdog/internal/state"
)

// shaky writes a state with one unstable, one recovering, one failing and one fine check.
func shaky(t *testing.T) string {
	sf := writeState(t,
		ent{"http", "nas", "OK", "no answer within 10 s", 2, time.Time{}, time.Time{}},
		ent{"http", "photos", "FAIL", "HTTP 502", 3, time.Now().Add(-time.Hour), time.Time{}},
		ent{"tcp", "dns", "OK", "port open, 0 ms", 0, time.Time{}, time.Time{}},
	)
	b, _ := os.ReadFile(sf)
	s := strings.Replace(string(b), `"fails":3,"value":"HTTP 502"`, `"fails":0,"oks":1,"value":"HTTP 502"`, 1)
	s = strings.Replace(s, `"fails":2,"value":"no answer within 10 s"`, `"fails":2,"value":"x","detail":"no answer within 10 s"`, 1)
	os.WriteFile(sf, []byte(s), 0o600)
	state.Beat(sf, time.Now())
	return sf
}

func TestStatusListShowsIntermediateStates(t *testing.T) {
	r := start(t, &App{Path: newCfg(t, "STATE_FILE="+shaky(t)+"\nHTTP_NAS=http://b/\nHTTP_PHOTOS=http://p/\nTCP_DNS=h:53\n"), Size: sized})
	r.wait("Services")
	f := r.frame()
	rs := check80(t, f)
	has(t, rs[0], "1 FAIL")
	has(t, f, "checking nas", "no answer within 10 s", "FAIL     photos", "HTTP 502", "OK")
	lacks(t, f, "[2/3]", "back 1/2")
	r.send("jjjjjj") // the bar moves off the rows to look at
	r.wait("dns: OK")
	raw := r.raw()
	has(t, raw, "1;38;5;220;48;5;234mchecking", "1;38;5;203;48;5;234mFAIL")
	r.send("\x03")
	r.finish()
}

func TestUnstableHeader(t *testing.T) {
	sf := writeState(t,
		ent{"http", "nas", "OK", "x", 1, time.Time{}, time.Time{}},
		ent{"tcp", "dns", "OK", "open", 0, time.Time{}, time.Time{}},
		ent{"tcp", "dns2", "OK", "open", 0, time.Time{}, time.Time{}},
		ent{"tcp", "dns3", "OK", "open", 0, time.Time{}, time.Time{}})
	state.Beat(sf, time.Now())
	p := newCfg(t, "STATE_FILE="+sf+"\nHTTP_NAS=http://b/\nTCP_DNS=h:53\n"+sysOff)
	for _, c := range []struct{ term, sgr string }{{"xterm-256color", "1;38;5;220;48;5;234m 1 OK, 1 checking"}, {"linux", "1;93;40m 1 OK, 1 checking"}} {
		r := start(t, &App{Path: p, Size: sized, Getenv: env("TERM", c.term, "LANG", "C.UTF-8")})
		r.wait("1 OK, 1 checking")
		has(t, check80(t, r.frame())[0], "1 OK, 1 checking")
		has(t, r.raw(), c.sgr)
		r.send("\x03")
		r.finish()
	}
	// the machine checks have no result in this state file: the list says checking, so the header may not say all OK
	r := start(t, &App{Path: newCfg(t, "STATE_FILE="+sf+"\nTCP_DNS=h:53\n"), Size: sized})
	r.wait("1 OK, 4 checking")
	lacks(t, check80(t, r.frame())[0], "all OK")
	r.send("\x03")
	r.finish()
	r = start(t, &App{Path: p, Size: sized, Getenv: env("TERM", "dumb")})
	r.wait("checking nas")
	r.send("\x03")
	r.finish()
}

// Every internal state of a check, as the list says it (one word) and the details say it (one
// sentence with the counters). Counters and warm-up are never in the list.
func TestStateWordAndSentence(t *testing.T) {
	now := time.Date(2026, 11, 14, 9, 0, 0, 0, time.Local)
	at := func(h, m int) time.Time { return time.Date(2026, 11, 14, h, m, 0, 0, time.Local) }
	cfg := config.Defaults() // FailAfter 3, RecoverAfter 2, Interval 60s
	for _, c := range []struct {
		name  string
		e     state.Entry
		stale bool
		word  string
		st    sty
		text  string
	}{
		{"no result yet", state.Entry{}, false, "checking", sRowDim, "checking, no result yet. The service runs the check within 1m."},
		{"no result, service down", state.Entry{}, true, "", sRowDim, "no result: the service is not running. Start it: sudo systemctl start little-watchdog"},
		{"off", state.Entry{ID: offID + "temp"}, false, "", sRowDim, "off, not checked, no alarms. Press e to turn it on."},
		{"warm-up", state.Entry{Type: "cpu", Reported: checks.UNKNOWN, Since: at(7, 45), NoValue: true, Value: "1% (1m of 15m avg)"}, false, "checking", sRowDim,
			"checking since 07:45, no verdict yet: the 15m average is being collected; the verdict comes within a round."},
		{"first value pending", state.Entry{Type: "cpu", Reported: checks.UNKNOWN, Since: at(7, 45), NoValue: true, Value: "first value at 07:46"}, false, "checking", sRowDim,
			"checking since 07:45, no verdict yet: the 15m average is being collected; the verdict comes within a round."},
		{"read error", state.Entry{Type: "temp", Reported: checks.UNKNOWN, Since: at(7, 45), NoValue: true, Value: "no sensor"}, false, "checking", sRowDim,
			"checking since 07:45, no verdict: the value could not be read. (no sensor)"},
		{"first try failed", state.Entry{Reported: checks.UNKNOWN, Since: at(7, 45), DownSince: at(7, 45), Fails: 1}, false, "checking", sWarn,
			"checking since 07:45, the last try failed (1 of 3). FAIL is shown after 3 failed tries in a row."},
		{"OK", state.Entry{Reported: checks.OK, Since: at(6, 0)}, false, "OK", sOK, "OK since 06:00"},
		{"OK, answers differently", state.Entry{Reported: checks.OK, Since: at(6, 0), Odd: true}, false, "OK", sWarn, "OK since 06:00"},
		{"OK, last try failed", state.Entry{Reported: checks.OK, Since: at(6, 0), DownSince: at(8, 30), Fails: 2}, false, "checking", sWarn,
			"checking since 08:30, the last try failed (2 of 3). FAIL is shown after 3 failed tries in a row."},
		{"FAIL", state.Entry{Reported: checks.FAIL, Since: at(8, 0), DownSince: at(7, 58), Fails: 3}, false, "FAIL", sFail,
			"FAIL since 07:58, after 3 tries failed in a row."},
		{"FAIL, answers again", state.Entry{Reported: checks.FAIL, Since: at(8, 0), DownSince: at(7, 58), Fails: 3, OKs: 1}, false, "FAIL", sFail,
			"FAIL since 07:58. It answers again: 1 of 2 good tries in a row, FAIL clears after 2."},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := &model{snap: snapshot{cfg: cfg, stale: c.stale}}
			word, st := m.listMark(c.e)
			if word != c.word || st != c.st {
				t.Errorf("list: %q style %v, want %q style %v", word, st, c.word, c.st)
			}
			if got := m.stateText(c.e, now); got != c.text {
				t.Errorf("details: %q\nwant      %q", got, c.text)
			}
		})
	}
	// with the service start known, the warm-up names the time of the verdict
	m := &model{snap: snapshot{cfg: cfg, foot: &state.Footprint{Started: at(8, 50)}}}
	warm := state.Entry{Type: "cpu", Reported: checks.UNKNOWN, Since: at(8, 50), NoValue: true, Value: "1% (1m of 15m avg)"}
	want := "checking since 08:50, no verdict yet: the 15m average is being collected; the verdict comes at about 09:05."
	if got := m.stateText(warm, now); got != want {
		t.Errorf("warm-up with start: %q\nwant %q", got, want)
	}
	// the stored partial average is old by then: the list and the Result row say it is collected
	if got, want := m.shownValue(warm, now), "collecting, verdict at about 09:05"; got != want {
		t.Errorf("warm-up value: %q, want %q", got, want)
	}
}
