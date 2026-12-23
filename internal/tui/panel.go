// SPDX-FileCopyrightText: the little-watchdog contributors
// SPDX-License-Identifier: MIT

package tui

import (
	"bytes"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/DockSeed/little-watchdog/internal/state"
)

// sysEvery is how often the pane re-reads /proc: the cadence of loadavg, so an idle
// screen is redrawn at most this often. A var for the tests.
var sysEvery = 5 * time.Second

// drawDetails is the pane that follows the cursor: the check (or host) under it at the top,
// and this machine right below, if there is room for it.
func (m *model) drawDetails(fr *frame, now time.Time) {
	w := min(fr.iw-1, maxDetail) // one cell of air after the separator
	var top func(curves bool, n int) []prow
	switch r, ok := m.cur(); {
	case !ok:
		top = func(bool, int) []prow { return m.emptyBlock() }
	case r.host != "":
		top = func(bool, int) []prow { return m.hostBlock(r, now, w) }
	default:
		top = func(curves bool, n int) []prow { return m.checkBlock(now, w, n, curves) }
	}
	// the curves are the first thing to give way on a low terminal
	t, sys := top(true, 6), m.machineBlock(now, w, true)
	fits := func() bool { return len(t)+1+len(sys) <= fr.ih }
	if !fits() {
		sys = m.machineBlock(now, w, false)
	}
	if !fits() {
		t = top(false, 3)
	}
	if !fits() { // low terminal: target and result on one line first
		t = top(false, 1)
	}
	if !fits() { // still too low: the machine block goes as a whole, never half
		t, sys = top(true, 3), nil
		if len(t) > fr.ih {
			t = top(false, 3)
		}
	}
	for i, r := range t {
		fr.prow(i, r)
	}
	for i, r := range sys {
		fr.prow(len(t)+1+i, r)
	}
}

// maxDetail is the widest the details get: a longer line would only be harder to read.
const maxDetail = 84

// emptyBlock is the top of the pane while there is no check to show.
func (m *model) emptyBlock() []prow {
	if m.snap.cfg == nil {
		return []prow{{{"Config is invalid: " + m.snap.cfgErr, sWarn}}}
	}
	return []prow{{{"Nothing to watch yet.", sCat}}, {{"Press a to add a check.", sBg}}}
}

// hostBlock is the pane of a host line: its checks and how each stands.
func (m *model) hostBlock(r lrow, now time.Time, w int) (rs []prow) {
	es := m.hostEnts(r)
	rs = append(rs, prow{{r.host, sCat}}, prow{{hostSummary(es), sRowDim}}, nil)
	nw := 10
	for _, e := range es {
		nw = max(nw, len([]rune(e.Name))+1)
	}
	nw = min(nw, max(w/2, 10))
	for _, e := range es {
		mk, ms := m.markOf(e)
		value := e.Value
		if unstable(e) && e.Detail != "" {
			value = e.Detail
		}
		rs = append(rs, prow{{fmt.Sprintf("%-7s", mk), ms}, {fmt.Sprintf("%-*s", nw, fit(e.Name, nw-1)), sBg}, {fit(value, max(w-7-nw, 1)), sRowDim}})
	}
	return rs
}

// prow is one panel line: runs of text in their styles.
type prow []seg

func (fr *frame) prow(y int, r prow) {
	x := 1
	for _, s := range r {
		if x >= fr.iw {
			return
		}
		x = fr.put(y, x, s.s, s.st) - fr.ix
	}
}

// labRows puts label l before the first of the lines and indents the rest.
func labRows(l string, lw int, lines []string, st sty) (rs []prow) {
	for i, p := range lines {
		if i > 0 {
			l = ""
		}
		rs = append(rs, prow{{fmt.Sprintf("%-*s", lw, l), sRowDim}, {p, st}})
	}
	return
}

// wrapAll keeps s if it fits, else breaks it at spaces, and words longer than w (URLs, paths) inside; at most n lines.
func wrapAll(s string, w, n int) []string {
	if len([]rune(s)) <= w {
		return []string{s} // fits: keep its spacing
	}
	var out []string
	for _, l := range wrap(s, w) {
		out = append(out, hardWrap(l, w)...)
	}
	if len(out) > n {
		out = out[:n]
		out[n-1] = fit(out[n-1]+"~", w)
	}
	return out
}

// checkBlock is the panel's top: everything the state file knows about the check under the cursor.
// Target and result take at most n lines.
func (m *model) checkBlock(now time.Time, w, n int, curves bool) (rs []prow) {
	e, _ := m.curEnt()
	const lw = 10
	vw := max(w-lw, 1)
	rs = append(rs, prow{{e.Name, sCat}})
	rs = append(rs, labRows("Type", lw, []string{e.Type}, sBg)...)
	if s, ok := m.target(e); ok && s.Target != "" {
		rs = append(rs, labRows("Address", lw, wrapAll(shortTarget(s.Target), vw, n), sBg)...)
		if s.Contains != "" {
			rs = append(rs, labRows("Text", lw, wrapAll(s.Contains, vw, n), sBg)...)
		}
	}
	if isMachine(e) && m.snap.cfg != nil {
		for _, sc := range sysChecks(m.snap.cfg) {
			if sc.typ == e.Type {
				rs = append(rs, labRows("Alarm", lw, wrapAll(sc.limit, vw, 2), sBg)...)
			}
		}
	}
	if isMachine(e) && !isOff(e) {
		rs = append(rs, labRows("Note", lw, wrapAll("Built in, on from the start. e changes the limit or turns it off.", vw, 2), sRowDim)...)
	}
	if e.Reported == "" { // configured, no result from the daemon (yet), or switched off
		return append(rs, labRows("State", lw, wrapAll(m.stateText(e, now), vw, 3), sRowDim)...)
	}
	srs := labRows("State", lw, wrapAll(m.stateText(e, now), vw, 3), sBg)
	if word, ws := m.markOf(e); len(srs) > 0 && strings.HasPrefix(srs[0][1].s, word) {
		srs[0] = prow{srs[0][0], {word, ws}, {strings.TrimPrefix(srs[0][1].s, word), sBg}}
	}
	rs = append(rs, srs...)
	value, vs := e.Value, sBg
	if unstable(e) && e.Detail != "" {
		value = e.Detail
	}
	if e.NoValue {
		value, vs = e.Value, sRowDim
	}
	if value == "" {
		value = "-"
	}
	rs = append(rs, labRows("Result", lw, wrapAll(value, vw, n), vs)...)
	checked := "not yet"
	if !e.LastRun.IsZero() {
		checked = m.checked(e, now)
	}
	rs = append(rs, labRows("Checked", lw, []string{checked}, sBg)...)
	if tg, st := m.tgRow(e, now); tg != "" {
		rs = append(rs, labRows("Telegram", lw, wrapAll(tg, vw, 2), st)...)
	}
	if curves {
		rs = append(rs, m.fineRows(e, now, lw, w)...)
		rs = append(rs, m.checkHistory(e, now, lw, w)...)
	}
	if e.Help != "" { // only set while the check fails
		rs = append(rs, prow{{"What to do", sCat}})
		for _, l := range wrapAll(e.Help, w, 3) {
			rs = append(rs, prow{{l, sBg}})
		}
	}
	return rs
}

// tgRow is the Telegram line of the details; "" while Telegram is off, which is not worth a line.
func (m *model) tgRow(e state.Entry, now time.Time) (string, sty) {
	c := m.snap.cfg
	switch {
	case c == nil || tgOff(c):
		return "", sBg
	case c.TelegramGap() != "":
		if c.TelegramGap() == "TELEGRAM_TOKEN" {
			return "token missing. m, Telegram sets it.", sWarn
		}
		return "chat not paired. m, Telegram pairs it.", sWarn
	case m.snap.tgErr() != "":
		return "not reachable since " + clock(m.snap.tg.ErrSince, now) + ". m, Telegram.", sFail
	case !e.LastMsgAt.IsZero():
		return "last message " + clock(e.LastMsgAt, now), sBg
	}
	return "no message yet", sBg
}

// sysInfo is what the panel read from /proc; each part carries its own error text.
type sysInfo struct {
	at      time.Time
	load    [3]string
	loadErr string
	up      time.Duration
	upErr   string
}

func (m *model) procRoot() string {
	if m.a.Proc != "" {
		return m.a.Proc
	}
	return "/proc"
}

// readSys re-reads /proc when the last read is older than sysEvery.
func (m *model) readSys(now time.Time) *sysInfo {
	if d := now.Sub(m.sys.at); !m.sys.at.IsZero() && d >= 0 && d < sysEvery {
		return &m.sys
	}
	if m.sysBuf == nil {
		m.sysBuf = make([]byte, 1024) // the files read here are far smaller
	}
	root, buf := m.procRoot(), m.sysBuf
	s := sysInfo{at: now}
	if b, err := readProc(filepath.Join(root, "loadavg"), buf); err != nil {
		s.loadErr = procErr(err)
	} else if f := bytes.Fields(b); len(f) < 3 {
		s.loadErr = "unexpected format"
	} else {
		s.load = [3]string{string(f[0]), string(f[1]), string(f[2])}
	}
	if b, err := readProc(filepath.Join(root, "uptime"), buf); err != nil {
		s.upErr = procErr(err)
	} else if f := bytes.Fields(b); len(f) < 1 {
		s.upErr = "unexpected format"
	} else if v, err := strconv.ParseFloat(string(f[0]), 64); err != nil || v < 0 {
		s.upErr = "unexpected format"
	} else {
		s.up = time.Duration(v * float64(time.Second))
	}
	m.sys = s
	return &m.sys
}

// readProc reads at most len(buf) bytes of a /proc file into buf.
func readProc(path string, buf []byte) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	n, err := io.ReadFull(f, buf)
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		err = nil
	}
	return buf[:n], err
}

func procErr(err error) string {
	switch {
	case os.IsNotExist(err):
		return "not found"
	case os.IsPermission(err):
		return "no permission"
	}
	return "not readable"
}

// machineBlock is the panel's bottom: load and uptime from /proc, and the 24 h curves. The
// pressure stall values (/proc/pressure) are not shown: nothing here acts on them.
func (m *model) machineBlock(now time.Time, w int, curves bool) (rs []prow) {
	s := m.readSys(now)
	const lw = 16
	vw := max(w-lw, 1)
	row := func(l, v string, st sty) { rs = append(rs, labRows(l, lw, wrapAll(v, vw, 2), st)...) }
	head := "Right now"
	if m.host != "" {
		head = m.host + " right now"
	}
	rs = append(rs, prow{{head, sCat}})
	if s.loadErr != "" {
		row("load 1/5/15 min", s.loadErr, sWarn)
	} else {
		row("load 1/5/15 min", fmt.Sprintf("%s %s %s on %s", s.load[0], s.load[1], s.load[2], plural(runtime.NumCPU(), "CPU", "CPUs")), sBg)
	}
	if s.upErr != "" {
		row("uptime", s.upErr, sWarn)
	} else {
		row("uptime", upText2(s.up), sBg)
	}
	if curves {
		rs = append(rs, m.historyBlock(now, w)...)
	}
	return rs
}

// ramText is the daemon's resident memory, at least 1 MB.
func ramText(f *state.Footprint) string { return fmt.Sprintf("%d MB", max((f.RSSKB+512)/1024, 1)) }

// writesText is how often the daemon writes its state file ("6.0 writes/h").
func writesText(f *state.Footprint, one, many string) string {
	up := f.At.Sub(f.Started)
	if up < 10*time.Minute {
		return plural(f.Writes, one, many) + " since start"
	}
	r := float64(f.Writes) / up.Hours()
	if r < 10 {
		return fmt.Sprintf("%.1f %s/h", r, many)
	}
	return fmt.Sprintf("%.0f %s/h", r, many)
}

// upText2 is a duration in its two largest units: "2 d 23 h", "5 h 12 min", "12 min".
func upText2(d time.Duration) string {
	mins := int(d / time.Minute)
	switch {
	case mins < 60:
		return fmt.Sprintf("%d min", mins)
	case mins < 24*60:
		return fmt.Sprintf("%d h %d min", mins/60, mins%60)
	}
	return fmt.Sprintf("%d d %d h", mins/(24*60), mins/60%24)
}

// shortTarget hides a URL's user info and query in the always-visible panel; Enter shows all.
func shortTarget(t string) string {
	u, err := url.Parse(t)
	if err != nil || u.Scheme == "" || u.Host == "" || u.User == nil && u.RawQuery == "" {
		return t
	}
	s := u.Scheme + "://"
	if u.User != nil {
		s += "***@"
	}
	s += u.Host + u.EscapedPath()
	if u.RawQuery != "" {
		s += "?..."
	}
	return s
}

// checked is the time of the result shown. The daemon saves an unchanged result only every
// 10 min, so when its last round is a later minute, that is said too instead of passing the
// saved time off as the latest check.
func (m *model) checked(e state.Entry, now time.Time) string {
	at := clock(e.LastRun, now)
	if b := m.snap.beat; !m.snap.stale && b.After(e.LastRun) {
		if last := clock(b, now); last != at {
			return at + ", saved result (last round " + last + ")"
		}
	}
	return at
}
