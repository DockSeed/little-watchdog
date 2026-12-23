// SPDX-FileCopyrightText: the little-watchdog contributors
// SPDX-License-Identifier: MIT

package tui

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/DockSeed/little-watchdog/internal/checks"
	"github.com/DockSeed/little-watchdog/internal/config"
	"github.com/DockSeed/little-watchdog/internal/state"
)

// snapshot is the config and state as last read; it feeds the header, the list and the panes.
type snapshot struct {
	cfg      *config.Config
	cfgErr   string
	es       []state.Entry
	esErr    string
	ok, bad  int
	failed   []string
	wait     int      // checks the list shows as "checking" (no verdict, or failing below FAIL_AFTER)
	good     int      // checks the list shows as OK
	shaky    []string // failing, but not reported yet (below FAIL_AFTER)
	odd      []string // OK, but not as the address promised (shown yellow)
	lastMsg  time.Time
	rows     []lrow // the check list, top to bottom
	ents     []state.Entry
	sel      []int // indexes into rows of the lines the cursor can stand on
	stale    bool  // the daemon has not beaten for two intervals
	age      time.Duration
	beat     time.Time      // the daemon's last round, zero when it never beat
	tg       state.Telegram // how the daemon's sends went
	dm       state.Deadman  // how the dead-man pings went
	linked   time.Time      // the setup's test message
	pairing  bool           // setup polls the bot right now
	pending  int            // messages waiting for Telegram
	up       state.Updates  // getUpdates conflict, if any
	foot     *state.Footprint
	hist     *state.Hist // 24 h of checks and host values, nil if the file has none
	fine     *state.Fine // the last 30 minutes of every measurement, nil if the daemon wrote none
	fineHint bool        // no fine history because the runtime directory is missing (old unit)
}

// errStale is how long an old send error stays red when nothing is waiting to be sent.
const errStale = 30 * time.Minute

// errAt is the time of the latest failed send.
func (s *snapshot) errAt() time.Time {
	if !s.tg.ErrAt.IsZero() {
		return s.tg.ErrAt
	}
	return s.tg.ErrSince
}

// tgErr is the current send problem; a test message after it counts as a fix.
func (s *snapshot) tgErr() string {
	if s.tg.Err == "" || s.linked.After(s.errAt()) || s.tgOld() {
		return ""
	}
	return s.tg.Err
}

// tgOld: the last send failed long ago and nothing waits, so no new attempt was made since.
func (s *snapshot) tgOld() bool {
	return s.tg.Err != "" && s.pending == 0 && time.Since(s.errAt()) > errStale
}

// tgLast is the last message that reached Telegram.
func (s *snapshot) tgLast() time.Time {
	if s.linked.After(s.tg.LastOKAt) {
		return s.linked
	}
	return s.tg.LastOKAt
}

// refresh re-reads what changed: the config only when its text differs, the state only when its file did.
func (m *model) refresh() {
	s := m.snap
	if txt := m.file.Text(); !m.cached || txt != m.cfgText || (m.mode == modeExplore) != m.cfgExplore {
		cfg, err := config.Parse(strings.NewReader(txt))
		if m.mode == modeExplore {
			cfg, err = config.Defaults(), nil // config unreadable: try the default state file
		}
		s.cfg, s.cfgErr = cfg, ""
		if err != nil {
			s.cfg, s.cfgErr = nil, err.Error()
		}
		m.cached, m.cfgText, m.cfgExplore, m.stSig = true, txt, m.mode == modeExplore, stateSig{}
	}
	if s.cfg == nil {
		s.es, s.esErr = nil, ""
	} else if sig := statSig(statePath(s.cfg)); sig != m.stSig || sig == (stateSig{}) {
		m.stSig = sig
		var err error
		var st state.Snap
		s.es, s.esErr, s.tg, s.dm, s.up, s.foot, s.hist = nil, "", state.Telegram{}, state.Deadman{}, state.Updates{}, nil, nil
		if st, err = state.ReadAll(statePath(s.cfg)); err != nil {
			s.esErr = err.Error()
		} else {
			s.es = st.Entries
			if st.Telegram != nil {
				s.tg = *st.Telegram
			}
			if st.Deadman != nil {
				s.dm = *st.Deadman
			}
			if st.Updates != nil {
				s.up = *st.Updates
			}
			s.foot, s.hist = st.Foot, st.Hist
		}
		if m.mode != modeExplore { // no config read: nothing to compare with, every entry shows
			s.es = inConfig(s.es, s.cfg)
		}
	}
	s.ok, s.bad, s.failed, s.shaky, s.odd, s.lastMsg, s.pending = 0, 0, nil, nil, nil, time.Time{}, 0
	for _, e := range s.es {
		switch e.Reported {
		case checks.OK, checks.UNKNOWN:
			if e.Fails > 0 {
				s.shaky = append(s.shaky, e.Name)
			} else if e.Reported == checks.OK {
				s.ok++
				if e.Odd {
					s.odd = append(s.odd, e.Name)
				}
			}
		case checks.FAIL:
			s.bad++
			s.failed = append(s.failed, e.Name)
		}
		s.pending += len(e.Pending)
		if e.LastMsgAt.After(s.lastMsg) {
			s.lastMsg = e.LastMsgAt
		}
	}
	m.readFine(&s)
	s.rows, s.ents, s.sel = buildRows(s.es, s.cfg)
	s.wait, s.good = 0, 0
	for _, e := range s.ents { // the words the list shows, so the header cannot say more than the list
		if isOff(e) {
			continue
		}
		switch w, _ := m.markOf(e); w {
		case wordChecking:
			s.wait++
		case wordOK:
			s.good++
		}
	}
	s.stale, s.age, s.pairing, s.linked, s.beat = false, 0, false, time.Time{}, time.Time{}
	if s.cfg != nil {
		s.pairing = config.PairingActive(m.file.Path, time.Now())
		s.linked, _ = config.LinkedAt(m.file.Path)
		s.age, s.stale = daemonAge(s.cfg, time.Now())
		s.beat, _ = state.LastBeat(s.cfg.StateFile, config.RAMStateFile(), s.cfg.OtherStateFile())
	}
	m.snap = s
}

// statePath is the state file to read. Right after a switch between disk and RAM the daemon
// still writes to the other place until its next cycle moves the state (and removes the old
// file): while the other file is the newer one, that one is read, so no "daemon not running".
func statePath(c *config.Config) string {
	o := c.OtherStateFile()
	if o == "" {
		return c.StateFile
	}
	mine, other := statSig(c.StateFile), statSig(o)
	if other != (stateSig{}) && (mine == (stateSig{}) || other.mtime.After(mine.mtime)) {
		return o
	}
	return c.StateFile
}

// daemonAge is the age of the daemon's heartbeat and whether it is too old. The heartbeat sits
// in the runtime directory (RAM), or next to the state file (either place, right after a
// switch) where the daemon cannot write there.
func daemonAge(c *config.Config, now time.Time) (time.Duration, bool) {
	return state.Stale(c.StateFile, c.StaleAfter(), now, config.RAMStateFile(), c.OtherStateFile())
}

type stateSig struct {
	mtime time.Time
	size  int64
}

func statSig(path string) stateSig {
	st, err := os.Stat(path)
	if err != nil {
		return stateSig{}
	}
	return stateSig{st.ModTime(), st.Size()}
}

func (m *model) size() (int, int) {
	if m.a.Size == nil {
		return 80, 24
	}
	return m.a.Size()
}

func clock(t, now time.Time) string {
	t = t.Local()
	if y1, m1, d1 := t.Date(); y1 == now.Year() && m1 == now.Month() && d1 == now.Day() {
		return t.Format("15:04")
	}
	if t.Year() != now.Year() {
		return t.Format("Jan 2 2006 15:04")
	}
	return t.Format("Jan 2 15:04")
}

func (m *model) target(e state.Entry) (spec config.CheckSpec, ok bool) {
	if m.snap.cfg != nil {
		for _, s := range m.snap.cfg.Checks {
			if s.ID() == e.ID {
				return s, true
			}
		}
	}
	return
}

// Words of the State column: the three states a person can act on.
const (
	wordOK       = "OK"
	wordFail     = "FAIL"
	wordChecking = "checking" // no verdict yet, or the last try failed and FAIL is not shown yet
)

// failAfter and recoverAfter are the configured round counts (0 when the config is invalid).
func (m *model) failAfter() int {
	if m.snap.cfg == nil {
		return 0
	}
	return m.snap.cfg.FailAfter
}

func (m *model) recoverAfter() int {
	if m.snap.cfg == nil {
		return 0
	}
	return m.snap.cfg.RecoverAfter
}

// noResult is the state text of a check the daemon has no result for.
func (m *model) noResult() string {
	if m.snap.stale {
		return "no result: the service is not running. " + startService
	}
	iv := "a round"
	if c := m.snap.cfg; c != nil {
		iv = every(c.Interval)
	}
	return "checking, no result yet. The service runs the check within " + iv + "."
}

// stateText is what the State row of the details says, in one sentence; it starts with the
// word the list shows. Counters and warm-up live here, not in the list.
func (m *model) stateText(e state.Entry, now time.Time) string {
	n, r := m.failAfter(), m.recoverAfter()
	failing := e.DownSince
	if failing.IsZero() {
		failing = e.Since
	}
	switch {
	case isOff(e):
		return "off, not checked, no alarms. Press e to turn it on."
	case e.Reported == "":
		return m.noResult()
	case e.Reported == checks.FAIL && e.OKs > 0:
		return fmt.Sprintf("%s since %s. It answers again: %d of %d good tries in a row, FAIL clears after %d.",
			wordFail, clock(failing, now), min(e.OKs, max(r-1, 1)), r, r)
	case e.Reported == checks.FAIL:
		return fmt.Sprintf("%s since %s, after %s failed in a row.", wordFail, clock(failing, now), plural(max(e.Fails, n), "try", "tries"))
	case e.Fails > 0:
		s := fmt.Sprintf("%s since %s, the last try failed (%d of %d).", wordChecking, clock(failing, now), e.Fails, n)
		if n > 0 {
			s += fmt.Sprintf(" FAIL is shown after %d failed tries in a row.", n)
		}
		return s
	case unread(e):
		return wordChecking + ", " + m.noVerdict(e, now)
	case e.Reported == checks.UNKNOWN:
		t, _ := state.ShownSince(e, m.started())
		return fmt.Sprintf("%s since %s, %s", wordChecking, clock(t, now), m.noVerdict(e, now))
	}
	return m.sinceText(e, now)
}

// warmUp: the CPU average is still being collected (NoValue, but not a read error).
func warmUp(e state.Entry) bool {
	return e.Type == "cpu" && (strings.HasPrefix(e.Value, "first value") || strings.HasSuffix(e.Value, " avg)"))
}

// unread: reported OK, but the last try gave no value (a read error): no verdict for now.
func unread(e state.Entry) bool { return e.Reported == checks.OK && e.NoValue && !warmUp(e) }

// noVerdict says why a check has no verdict yet. The daemon marks a warm-up only in the
// text of the value (CPU: "first value at 08:22", "1% (1m of 15m avg)"); anything else
// without a verdict is a value that could not be read, and the value says why.
func (m *model) noVerdict(e state.Entry, now time.Time) string {
	if !warmUp(e) {
		s := "no verdict: the value could not be read."
		if e.Value != "" {
			s += " (" + e.Value + ")"
		}
		return s
	}
	c := m.snap.cfg
	if c == nil {
		return "no verdict yet: the average is being collected."
	}
	s := "no verdict yet: the " + every(c.CPUWindow) + " average is being collected"
	if at := m.verdictAt(now); !at.IsZero() {
		return s + "; the verdict comes at about " + at.Local().Format("15:04") + "."
	}
	return s + "; the verdict comes within a round."
}

// verdictAt is when the CPU verdict is due: the service start plus the window (the first sample is
// taken at the start). Zero when the start is unknown or the time has passed.
func (m *model) verdictAt(now time.Time) time.Time {
	if st := m.started(); !st.IsZero() && m.snap.cfg != nil {
		if at := st.Add(m.snap.cfg.CPUWindow); at.After(now) {
			return at
		}
	}
	return time.Time{}
}

// shownValue is the value for the list and the details. The state file is not written for each
// warm-up round (disk writes), so its partial average or "first value at" would be old: during the
// warm-up the screen says that it is being collected instead.
func (m *model) shownValue(e state.Entry, now time.Time) string {
	if !e.NoValue || !warmUp(e) {
		return e.Value
	}
	if at := m.verdictAt(now); !at.IsZero() {
		return "collecting, verdict at about " + at.Local().Format("15:04")
	}
	return "collecting the average"
}

// entryHint is the one sentence under the list on a narrow terminal, where the details are a
// view of their own: the state of the check under the cursor.
func (m *model) entryHint(e state.Entry, now time.Time) string {
	return e.Name + ": " + m.stateText(e, now)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %s", n, many)
}

func every(d time.Duration) string { return checks.Compact(d) }

// markOf is the word of the State column and its style.
func (m *model) markOf(e state.Entry) (string, sty) {
	switch {
	case unstable(e):
		return wordChecking, sWarn
	case unread(e):
		return wordChecking, sRowDim
	case e.Reported == checks.OK && e.Odd:
		return wordOK, sWarn // it answers, but not as the address promised
	case e.Reported == checks.OK:
		return wordOK, sOK
	case e.Reported == checks.FAIL:
		return wordFail, sFail
	}
	return wordChecking, sRowDim
}

// listMark is markOf for the list: a check that is off, or that waits for a daemon which does
// not run, has no word.
func (m *model) listMark(e state.Entry) (string, sty) {
	if isOff(e) || e.Reported == "" && m.snap.stale {
		return "", sRowDim
	}
	return m.markOf(e)
}

// unstable: failing, but below FAIL_AFTER, so not reported yet.
func unstable(e state.Entry) bool { return e.Reported != checks.FAIL && e.Fails > 0 }

// started is the daemon's start from its last state write (zero if unknown).
func (m *model) started() time.Time {
	if m.snap.foot == nil {
		return time.Time{}
	}
	return m.snap.foot.Started
}

// sinceText is "OK since 06:00", with the older time when the daemon restarted meanwhile.
func (m *model) sinceText(e state.Entry, now time.Time) string {
	rep := e
	rep.DownSince = time.Time{} // the reported state, not the streak
	t, clamped := state.ShownSince(rep, m.started())
	word := wordOK
	if e.Reported != checks.OK {
		word = string(e.Reported)
	}
	s := fmt.Sprintf("%s since %s", word, clock(t, now))
	if clamped {
		s = fmt.Sprintf("%s since the service start at %s", word, clock(t, now))
		if b := clock(e.Since, now); b != clock(t, now) {
			s += " (before that since " + b + ")"
		}
	}
	return s
}

// day is a clock time for today, else the date ("Nov 2").
func day(t, now time.Time) string {
	if t.IsZero() {
		return "-"
	}
	if c := clock(t, now); len(c) == 5 {
		return c
	}
	if t.Local().Year() != now.Year() {
		return t.Local().Format("Jan '06")
	}
	return t.Local().Format("Jan 2")
}

// Column positions shared by the check lists (Status, Remove check, System checks).

// startService is what to do when the daemon does not run.
const startService = "Start it: sudo systemctl start little-watchdog"

// daemonDown is the hint when there is no fresh heartbeat.
const daemonDown = "Service not running. " + startService

// inConfig drops the service checks the config no longer names: the state file keeps them until
// the daemon's next round, but a removed check is gone from the list, the counts and the header
// at once. The state file itself is not touched.
func inConfig(es []state.Entry, c *config.Config) []state.Entry {
	have := map[string]bool{}
	for _, s := range c.Checks {
		have[s.ID()] = true
	}
	return slices.DeleteFunc(es, func(e state.Entry) bool { return isServiceType(e.Type) && !have[e.ID] })
}
