// SPDX-FileCopyrightText: the little-watchdog contributors
// SPDX-License-Identifier: MIT

package tui

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/DockSeed/little-watchdog/internal/checks"
	"github.com/DockSeed/little-watchdog/internal/config"
	"github.com/DockSeed/little-watchdog/internal/state"
)

// The check list: this machine, then the hosts with their checks, then the single checks.

var (
	serviceTypes = state.ServiceTypes
	hostTypes    = state.MachineTypes
)

// Section headers of the list; "Services" is the word /status uses too.
const hostsHead = "Hosts"

// lrow is one line of the list.
type lrow struct {
	hdr   string // a section header (the cursor skips it), or
	host  string // a host with two or more checks, which follow it, or
	ent   int    // a check: index into the entry list
	child bool   // a check under its host
	kids  []int  // host: the entry indexes of its checks
}

// offID marks an own-host check that is switched off: it has no state, but a line to turn it on.
const offID = "off:"

func isOff(e state.Entry) bool { return strings.HasPrefix(e.ID, offID) }

// isMachine: one of this machine's own checks (cpu, memory, disk, temperature).
func isMachine(e state.Entry) bool { return state.Rank(hostTypes, e.Type) < len(hostTypes) }

// withConfigured adds what the config enables but the daemon has no result for yet, so a new
// check shows at once; and the own-host checks that are off, so the list can turn them on.
func withConfigured(es []state.Entry, c *config.Config) []state.Entry {
	if c == nil {
		return es
	}
	have := map[string]bool{}
	for _, e := range es {
		have[e.ID] = true
	}
	out := slices.Clone(es)
	for _, sc := range sysChecks(c) { // off wins over a state the daemon has not dropped yet
		if !sc.on {
			out = slices.DeleteFunc(out, func(e state.Entry) bool { return e.Type == sc.typ })
		}
	}
	names := shownNames(c)
	for i, e := range out { // the name as the config has it now, before the daemon's next round
		if n := names[e.ID]; n != "" {
			out[i].Name = n
		}
	}
	for _, s := range c.Checks {
		if !have[s.ID()] {
			out = append(out, state.Entry{ID: s.ID(), Name: names[s.ID()], Type: s.Type, NoValue: true, Value: "no result yet"})
		}
	}
	for _, sc := range sysChecks(c) {
		seen := slices.ContainsFunc(out, func(e state.Entry) bool { return e.Type == sc.typ })
		switch {
		case !sc.on:
			out = append(out, state.Entry{ID: offID + sc.typ, Name: sc.name, Type: sc.typ, NoValue: true, Value: "off"})
		case !seen:
			v := "no result yet"
			if sc.typ == "temp" && len(es) > 0 {
				v = "not running: no sensor?"
			}
			out = append(out, state.Entry{ID: "sys:" + sc.typ, Name: sc.name, Type: sc.typ, NoValue: true, Value: v})
		}
	}
	return out
}

// shownNames are the names of the checks as the list shows them: no two alike (config.Names),
// and none like the host line it stands under, which carries the address already.
func shownNames(c *config.Config) map[string]string {
	hosts, n := hostsOf(c), map[string]int{}
	for _, h := range hosts {
		n[h]++
	}
	var lines []string
	for _, s := range c.Checks {
		if h := hosts[s.ID()]; n[h] >= 2 && strings.EqualFold(s.Shown(), h) {
			lines = append(lines, s.Shown())
		}
	}
	return config.Names(c.Checks, lines...)
}

// buildRows lays the entries out: this machine, the hosts with two or more checks, then the
// rest. Nothing here depends on a result, so no row moves when a state changes. ents is in
// display order, sel are the rows the cursor can stand on.
func buildRows(es []state.Entry, c *config.Config) (rows []lrow, ents []state.Entry, sel []int) {
	es = withConfigured(es, c)
	hosts := hostsOf(c)
	add := func(r lrow) {
		if r.hdr == "" {
			sel = append(sel, len(rows))
		}
		rows = append(rows, r)
	}
	check := func(e state.Entry, child bool) int {
		add(lrow{ent: len(ents), child: child})
		ents = append(ents, e)
		return len(ents) - 1
	}
	var mach, svc []state.Entry
	for _, e := range es {
		switch {
		case isMachine(e):
			mach = append(mach, e)
		case state.Rank(serviceTypes, e.Type) < len(serviceTypes):
			svc = append(svc, e)
		}
	}
	sort.SliceStable(mach, func(i, j int) bool { return state.Rank(hostTypes, mach[i].Type) < state.Rank(hostTypes, mach[j].Type) })
	sort.SliceStable(svc, func(i, j int) bool {
		return state.Rank(serviceTypes, svc[i].Type) < state.Rank(serviceTypes, svc[j].Type)
	})
	if len(mach) > 0 {
		add(lrow{hdr: state.MachineHead})
		for _, e := range mach {
			check(e, false)
		}
	}
	n := map[string]int{}
	for _, e := range svc {
		if h := hosts[e.ID]; h != "" {
			n[h]++
		}
	}
	var multi []string
	for _, e := range svc {
		if h := hosts[e.ID]; n[h] >= 2 && !slices.Contains(multi, h) {
			multi = append(multi, h)
		}
	}
	sort.SliceStable(multi, func(i, j int) bool { return hostLess(multi[i], multi[j]) })
	if len(multi) > 0 {
		add(lrow{hdr: hostsHead})
	}
	for _, h := range multi {
		hi := len(rows)
		add(lrow{host: h})
		for _, e := range svc {
			if hosts[e.ID] == h {
				rows[hi].kids = append(rows[hi].kids, check(e, true))
			}
		}
	}
	first := true
	for _, e := range svc {
		if n[hosts[e.ID]] >= 2 {
			continue
		}
		if first {
			add(lrow{hdr: state.ServiceHead})
			first = false
		}
		check(e, false)
	}
	return
}

// cur is the line under the cursor.
func (m *model) cur() (lrow, bool) {
	s := m.snap.sel
	if len(s) == 0 {
		return lrow{}, false
	}
	return m.snap.rows[s[min(max(m.scur, 0), len(s)-1)]], true
}

// curEnt is the check under the cursor; false on a host line or an empty list.
func (m *model) curEnt() (state.Entry, bool) {
	r, ok := m.cur()
	if !ok || r.host != "" {
		return state.Entry{}, false
	}
	return m.snap.ents[r.ent], true
}

// hostEnts are the checks of the host under the cursor.
func (m *model) hostEnts(r lrow) (es []state.Entry) {
	for _, i := range r.kids {
		es = append(es, m.snap.ents[i])
	}
	return
}

// hostMark sums a host up in one mark: the worst of its checks.
func (m *model) hostMark(es []state.Entry) (string, sty) {
	worst, ws := wordOK, sOK
	rankOf := map[sty]int{sOK: 0, sWarn: 1, sRowDim: 2, sFail: 3}
	for _, e := range es {
		if mk, st := m.markOf(e); rankOf[st] > rankOf[ws] {
			worst, ws = mk, st
		}
	}
	return worst, ws
}

// hostSummary is "3 checks, 1 FAIL, 1 checking".
func hostSummary(es []state.Entry) string {
	bad, shaky := 0, 0
	for _, e := range es {
		if e.Reported == checks.FAIL {
			bad++
		} else if unstable(e) {
			shaky++
		}
	}
	s := plural(len(es), "check", "checks")
	if bad > 0 {
		s += fmt.Sprintf(", %d FAIL", bad)
	}
	if shaky > 0 {
		s += fmt.Sprintf(", %d %s", shaky, wordChecking)
	}
	return s
}

// Columns of the list, from its left edge: the mark, the name, the last result, since when.
const (
	colMark = 1
	colName = colMark + 9 // the widest word, "checking", and a blank
)

// scrollOff keeps row sel inside a window of room rows.
func scrollOff(sel, total, room int) int {
	return max(min(sel-room+1, total-room), 0)
}

// drawList draws the list in fr and returns the hint for the hint bar.
func (m *model) drawList(fr *frame, now time.Time) string {
	if m.snap.cfg == nil {
		fr.put(0, colMark, "Config is invalid: "+m.snap.cfgErr, sBg)
		return ""
	}
	rows := m.snap.rows
	cur, ok := m.cur()
	if !ok {
		fr.put(0, colMark, "No checks yet. Press a to add one.", sBg)
		return m.emptyHint()
	}
	curRow := m.snap.sel[min(max(m.scur, 0), len(m.snap.sel)-1)]
	selRow := curRow
	if selRow == m.snap.sel[0] { // the first line: show the headers above it too
		selRow = 0
	}
	longest := 0
	for _, r := range rows {
		switch {
		case r.host != "":
			longest = max(longest, len([]rune(r.host)))
		case r.hdr == "":
			longest = max(longest, len([]rune(m.snap.ents[r.ent].Name))+2*btoi(r.child))
		}
	}
	w := fr.iw
	nw := min(max(longest+1, 12), max(w*2/5, 12))
	sx := w - 7 // Since
	if w < 56 {
		sx = w
	}
	vx := colName + nw
	vw := max(sx-vx-1, 0)
	heads := []struct {
		x int
		s string
	}{{colMark, "State"}, {colName, "Check"}, {vx, "Last result"}}
	if sx < w {
		heads = append(heads, struct {
			x int
			s string
		}{sx, "Since"})
	}
	for i, h := range heads {
		hw := w - h.x
		if i+1 < len(heads) {
			hw = heads[i+1].x - h.x - 1
		}
		fr.put(0, h.x, fit(h.s, max(hw, 0)), sRowDim)
	}
	room := max(fr.ih-1, 1)
	off := scrollOff(selRow, len(rows), room)
	g := fr.th.g
	for i := off; i < len(rows) && i-off < room; i++ {
		r, y := rows[i], i-off+1
		focus := r.hdr == "" && i == curRow
		if r.hdr != "" {
			fr.put(y, colMark+1, r.hdr, sCat)
			continue
		}
		ts, ds := sBg, sRowDim
		if focus {
			ts, ds = sFocus, sFocusDim
			fr.row(y, sFocus)
		}
		if r.host != "" {
			mk, ms := m.hostMark(m.hostEnts(r))
			if focus {
				ms = sFocus
			}
			bold := sRowBold
			if focus {
				bold = sFocus
			}
			fr.put(y, colMark, mk, ms)
			fr.put(y, colName, fit(r.host, nw-1), bold)
			fr.put(y, vx, fit(hostSummary(m.hostEnts(r)), vw), ds)
			continue
		}
		e := m.snap.ents[r.ent]
		mk, ms := m.listMark(e)
		if focus {
			ms = sFocus
		}
		ind := 2 * btoi(r.child)
		fr.put(y, colMark, mk, ms)
		fr.put(y, colName+ind, fit(e.Name, nw-1-ind), ts)
		value := m.shownValue(e, now)
		if unstable(e) && e.Detail != "" {
			value = e.Detail
		}
		vs := ts
		if e.NoValue { // no verdict: show it, dimmed, not an older failure text
			vs = ds
		}
		fr.put(y, vx, fit(value, vw), vs)
		if sx < w && e.Reported != "" {
			since, _ := state.ShownSince(e, m.started())
			fr.put(y, sx, day(since, now), ts)
		}
	}
	if len(m.snap.cfg.Checks) == 0 { // only the built-in checks: say how to start
		y := len(rows) + 2
		for _, l := range wrap("No check of yours yet. Press a to add a host, a web page or a port to watch.", max(w-colMark-1, 1)) {
			if y <= room {
				fr.put(y, colMark, l, sBg)
			}
			y++
		}
	}
	// the list goes on above or below the window
	if off > 0 {
		fr.put(1, w-1, string([]rune(g.updown)[0]), sRowDim)
	}
	if off+room < len(rows) {
		fr.put(room, w-1, string([]rune(g.updown)[1]), sRowDim)
	}
	return m.listHint(cur, now)
}

// emptyHint is the hint bar when the list has nothing to show.
func (m *model) emptyHint() string {
	if m.snap.stale {
		return daemonDown
	}
	return ""
}

// firstRound is the one sentence while the running service has written no result yet.
func (m *model) firstRound() string {
	iv := "a round"
	if c := m.snap.cfg; c != nil {
		iv = every(c.Interval)
	}
	return "No results yet. The service runs the checks within " + iv + "."
}

// listHint is the hint bar under the list on a narrow terminal, where the details are a view of
// their own: what the line under the cursor says. A wide terminal has the details beside the list.
func (m *model) listHint(r lrow, now time.Time) string {
	if m.snap.stale {
		return daemonDown
	}
	if t := m.tgTroubleLine(now); t != "" {
		return t
	}
	if len(m.snap.es) == 0 {
		return m.firstRound()
	}
	if r.host != "" {
		return r.host + ": " + hostSummary(m.hostEnts(r)) + "."
	}
	return m.entryHint(m.snap.ents[r.ent], now)
}

// listKey: the keys of the list; a narrow terminal has details as a view of their own.
func (m *model) listKey(k Key) {
	m.scur = move(k, min(m.scur, max(len(m.snap.sel)-1, 0)), len(m.snap.sel))
	if k.Code == Enter {
		if w, _ := m.size(); w < twoColMin && len(m.snap.sel) > 0 {
			m.dk = dDetails
		}
		return
	}
	if k.Code != Rune {
		return
	}
	switch k.R {
	case 'a', 'A':
		m.addHere()
	case 'e', 'E':
		m.editCheck()
	case 'd', 'D':
		m.removeCheck()
	case 'm', 'M':
		m.dk, m.mcur, m.flow = dMenu, 0, "Menu"
	case 'q', 'Q':
		m.askQuit()
	case '?':
		m.help = true
	}
}

// keyOf is the config key of a check.
func keyOf(s config.CheckSpec) string { return strings.ToUpper(s.Type) + "_" + strings.ToUpper(s.Name) }

// removeCheck asks, then takes the check under the cursor out of the config.
func (m *model) removeCheck() {
	if locked("Remove check", m.mode) {
		m.denyLocked("Remove check")
		return
	}
	if r, ok := m.cur(); ok && r.host != "" {
		m.removeHost(r)
		return
	}
	e, ok := m.curEnt()
	switch {
	case !ok:
		return
	case isMachine(e):
		m.note = e.Name + " is one of this machine's own checks: e turns it off."
		return
	}
	s, found := m.target(e)
	if !found {
		m.note = e.Name + " is not in the config, there is nothing to remove."
		return
	}
	name, key := e.Name, keyOf(s) // the name as the list shows it
	m.flow = "Remove check"
	m.cf = &confirm{
		title: "Remove check", btns: [2]string{"Remove", "Cancel"}, idx: 1, // starts on Cancel: d Enter removes nothing
		lines: []string{"Remove " + name + "?", "It is no longer checked or reported."},
		answer: func(yes bool) {
			if !yes {
				return
			}
			tmp := m.file.Clone()
			tmp.Remove(key)
			m.lines = nil
			m.commit(tmp, "Removed "+name+".")
		}}
}

// removeHost asks, then takes every check of the host under the cursor out of the config.
func (m *model) removeHost(r lrow) {
	var names, keys []string
	for _, e := range m.hostEnts(r) {
		if s, ok := m.target(e); ok {
			names, keys = append(names, e.Name), append(keys, keyOf(s))
		}
	}
	if len(keys) == 0 {
		return
	}
	shown := names
	if len(shown) > 6 {
		shown = append(slices.Clone(shown[:6]), fmt.Sprintf("... and %d more", len(names)-6))
	}
	m.flow = "Remove checks"
	m.cf = &confirm{
		title: "Remove checks", btns: [2]string{"Remove", "Cancel"}, idx: 1,
		lines: []string{"Remove all " + plural(len(keys), "check", "checks") + " of " + r.host + "?", strings.Join(shown, ", ") + ".", "They are no longer checked or reported."},
		answer: func(yes bool) {
			if !yes {
				return
			}
			tmp := m.file.Clone()
			for _, k := range keys {
				tmp.Remove(k)
			}
			m.lines = nil
			m.commit(tmp, "Removed "+plural(len(keys), "check", "checks")+" of "+r.host+".")
		}}
}

// askQuit asks before leaving; the service keeps running either way.
func (m *model) askQuit() {
	bg := "The service keeps running in the background."
	if m.snap.stale {
		bg = "The service is not running (see the hint below)."
	}
	m.cf = &confirm{title: "Quit", btns: [2]string{"Quit", "Cancel"}, noKeys: true,
		lines:  []string{"Quit little-wd?", bg},
		answer: func(yes bool) { m.quit = yes }}
}
