// SPDX-FileCopyrightText: the little-watchdog contributors
// SPDX-License-Identifier: MIT

package tui

import (
	"fmt"
	"strings"
	"time"
)

// What the side pane (on a narrow terminal the whole view) shows besides the details: masks,
// results, questions and help. They are laid out as plain lines, no box and no title: the
// title of the view is the line at the top.

// maxField is the widest an input field gets; a longer text scrolls inside it.
const maxField = 40

// maxText is the widest a line of text gets before it wraps.
const maxText = 72

// seg is a run of text in one style inside a line.
type seg struct {
	s  string
	st sty
}

type drow struct{ segs []seg }

func line(s string, st sty) drow { return drow{segs: []seg{{s, st}}} }

func wrapRows(s string, w int, st sty) (rs []drow) {
	for _, l := range wrap(s, w) {
		rs = append(rs, line(l, st))
	}
	return
}

// cw is the width of the text in this area: one cell of air on each side, at most maxText.
func (fr *frame) cw() int { return min(max(fr.iw-2, 20), maxText) }

// pst turns the styles of the masks into the plain ones: the pane has no dialog box.
func pst(s sty) sty {
	switch s {
	case sDlg:
		return sBg
	case sDbox:
		return sBox
	case sDtitle:
		return sCat
	case sDbold:
		return sRowBold
	case sDdim:
		return sRowDim
	case sDfail:
		return sFail
	}
	return s
}

// lines draws rows from the top of the area, one cell in from the left edge.
func (fr *frame) lines(rs []drow) {
	for i, r := range rs {
		x := 1
		for _, s := range r.segs {
			x = fr.put(i, x, s.s, pst(s.st)) - fr.ix
		}
	}
}

// buttons lays the buttons out in as many rows as w needs.
func (fr *frame) buttons(names []string, focus, w int) (rs []drow) {
	r, n := drow{}, 0
	for i, name := range names {
		st := sBtn
		if i == focus {
			st = sBtnOn
		}
		b := "[ " + name + " ]"
		if n > 0 && n+2+len([]rune(b)) > w {
			rs, r, n = append(rs, r), drow{}, 0
		}
		if n > 0 {
			r.segs = append(r.segs, seg{"  ", sDlg})
			n += 2
		}
		r.segs = append(r.segs, seg{b, st})
		n += len([]rune(b))
	}
	return append(rs, r)
}

// fieldView cuts v to fw cells. Focused, it returns the text before the caret, the
// caret cell and the rest (filled with "_"); a long value scrolls to keep the caret in view.
func fieldView(v string, fw, pos int, focus bool) (pre, cur, post string) {
	r := []rune(v)
	fw = max(fw, 1)
	if !focus {
		if len(r) > fw {
			return string(r[:fw-1]) + ">", "", ""
		}
		return v, "", ""
	}
	p := min(max(pos, 0), len(r))
	st := 0
	if len(r)+1 > fw {
		st = max(p-fw+2, 0)
	}
	cells := make([]rune, fw)
	for i := range cells {
		switch c := st + i; {
		case c < len(r):
			cells[i] = r[c]
		default:
			cells[i] = '_'
		}
	}
	if st > 0 {
		cells[0] = '<'
	}
	if st+fw < len(r) {
		cells[fw-1] = '>'
	}
	cx := max(min(p-st, fw-1), 0)
	c := " "
	if p < len(r) {
		c = string(r[p])
	}
	return string(cells[:cx]), c, string(cells[cx+1:])
}

func (m *model) drawForm(fr *frame) (string, []kv) {
	f := m.form
	if f.mk != nil && f.phase != phInput {
		return m.drawMaskRun(fr, f)
	}
	ks := f.spec
	w := fr.cw()
	var rows []drow
	class, fi := f.at()
	lw := 10
	for _, l := range ks.labels {
		lw = max(lw, len(l)+2)
	}
	fw := min(max(w-lw, 1), maxField)
	for i, l := range ks.labels {
		if f.hidden(i) {
			continue
		}
		if h := ks.heads[i]; h != "" {
			rows = append(rows, line("", sDlg), line(h, sDtitle))
		}
		v := f.vals[i]
		if f.secret && i == 0 && !f.reveal {
			v = strings.Repeat("*", len([]rune(v)))
		}
		r := drow{segs: []seg{{fmt.Sprintf("%-*s", lw, l), sDdim}}}
		focus := class == 0 && fi == i
		switch {
		case f.choice(i):
			if focus {
				r.segs[0].st = sDbold
			}
			var opts []seg
			total := 0
			for _, o := range ks.opts[i] {
				mk, st := fr.th.g.radOff, sDlg
				if o == v {
					mk, st = fr.th.g.radOn, sDbold
					if focus {
						st = sBtnOn
					}
				}
				opts = append(opts, seg{mk + " " + o, st})
				total += len([]rune(mk+" "+o)) + 2
			}
			if lw+total <= w { // side by side, else one below the other
				for _, o := range opts {
					r.segs = append(r.segs, o, seg{"  ", sDlg})
				}
				break
			}
			r.segs = append(r.segs, opts[0])
			rows = append(rows, r)
			for _, o := range opts[1:] {
				rows = append(rows, drow{segs: []seg{{strings.Repeat(" ", lw), sDlg}, o}})
			}
			continue
		case focus:
			r.segs[0].st = sDbold
			pre, cur, post := fieldView(v, fw, f.pos[i], true)
			r.segs = append(r.segs, seg{pre, sDbold}, seg{cur, sCaret}, seg{post, sDbold})
		default:
			pre, _, _ := fieldView(v, fw, 0, false)
			r.segs = append(r.segs, seg{pre, sDlg})
		}
		rows = append(rows, r)
	}
	if f.cur != "" {
		rows = append(rows, line("", sDlg))
		rows = append(rows, wrapRows(f.cur, w, sDdim)...)
	}
	rows = append(rows, line("", sDlg))
	if f.res != "" {
		for _, l := range strings.Split(f.res, "\n") {
			rows = append(rows, wrapRows(l, w, sDlg)...)
		}
	}
	switch {
	case f.err != "":
		rows = append(rows, wrapRows("Error: "+f.err, w, sDbold)...)
	case f.note != "":
		rows = append(rows, wrapRows(f.note, w, sDdim)...)
	}
	focus := -1
	if class == 1 {
		focus = fi
	}
	rows = append(rows, line("", sDlg))
	rows = append(rows, fr.buttons(f.btns, focus, w)...)
	if f.foot != "" {
		rows = append(rows, line("", sDlg))
		rows = append(rows, wrapRows(f.foot, w, sDdim)...)
	}
	fr.lines(rows)
	enter := "next" // Enter on the last field runs the first button; on a button it presses it
	switch {
	case class == 1:
		enter = "choose"
	case f.lastField(fi) && len(f.btns) > 0:
		enter = strings.ToLower(f.btns[0])
	}
	keys := []kv{{fr.th.g.updown + " Tab", "move"}, {"Enter", enter}, {"Esc", "back"}}
	if f.secret {
		keys = append(keys, kv{"Ctrl-R", "show/hide"})
	}
	hint := ""
	if class == 0 && fi < len(ks.hints) {
		hint = ks.hints[fi]
	}
	return hint, keys
}

func (m *model) drawTelegram(fr *frame, now time.Time) {
	t := m.tg
	if t == nil {
		t = &tgState{}
	}
	names := []string{"Bot token", "Webhook", "Link your chat", "Test message"}
	var rows []drow
	for i, n := range names {
		mk := fr.th.g.off
		if t.done[i] {
			mk = fr.th.g.on
		}
		r := drow{segs: []seg{{mk, sDbold}, {fmt.Sprintf(" %d  %-16s", i+1, n), sDlg}}}
		if t.note[i] != "" && (i != 2 || t.done[2]) {
			r.segs = append(r.segs, seg{t.note[i], sDdim})
		}
		if i == 2 && t.code != "" && !t.done[2] {
			r.segs = append(r.segs, seg{"send this to " + t.bot + ":", sDdim})
		}
		rows = append(rows, r)
		if i == 2 && t.code != "" && !t.done[2] {
			// No live countdown: a redraw every second clears a mouse selection,
			// and the code must stay copyable.
			rows = append(rows,
				drow{segs: []seg{{strings.Repeat(" ", 23+4), sDlg}, {"/start " + t.code, sDtitle}}},
				drow{segs: []seg{{strings.Repeat(" ", 23), sDlg}, {"waiting until " + clock(t.until, now), sDdim}}})
		}
	}
	rows = append(rows, line("", sDlg))
	rows = append(rows, fr.buttons([]string{"Cancel"}, 0, fr.cw())...)
	fr.lines(rows)
}

func (m *model) drawResult(fr *frame) (string, []kv) {
	w := fr.cw()
	var rows []drow
	hint, keys := "", []kv{{"Any key", "back"}}
	if m.cancel != nil {
		hint, keys = "Working ... Esc cancels, nothing is saved then.", []kv{{"Esc", "cancel"}}
		rows = append(rows, line("Working ...", sDlg))
	}
	for _, l := range m.lines {
		rows = append(rows, wrapRows(l, w, sDlg)...)
	}
	fr.lines(rows)
	return hint, keys
}

// drawConfirm asks in the pane, not over it: the list stays where it is.
func (m *model) drawConfirm(fr *frame) {
	c := m.cf
	var rows []drow
	for i, l := range c.lines {
		st := sDlg
		if i == 0 {
			st = sDbold
		}
		rows = append(rows, wrapRows(l, fr.cw(), st)...)
	}
	rows = append(rows, line("", sDlg))
	rows = append(rows, fr.buttons(c.btns[:], c.idx, fr.cw())...)
	fr.lines(rows)
}

func (m *model) drawHelp(fr *frame) {
	g := fr.th.g
	k := func(a, b string) drow {
		return drow{segs: []seg{{fmt.Sprintf("%-12s", a), sKey2}, {b, sDlg}}}
	}
	rows := []drow{
		k(g.updown+" / j k", "move in the list"),
		k("a", "add a check; on a host, its next port comes first"),
		k("e", "edit a check; machine check: limit, on/off"),
		k("d", "remove a check, or all of a host's (asks first)"),
		k("m", "menu: Telegram, dead-man's switch, settings"),
		k("q", "quit (asks first)"),
		k("Esc", "back, close; never quits"),
		k("Tab", "next field or button in a mask"),
		k("Ctrl-R", "show or hide a secret you type"),
	}
	if fr.w < twoColMin {
		rows = append(rows[:1], append([]drow{k("Enter", "show the check in full, Esc comes back")}, rows[1:]...)...)
	}
	text := []string{
		"State: OK, FAIL, or checking (no result yet, or the last try failed and FAIL is not shown yet). Counts and the reason are in the details.",
		"Since: when that state began.",
		"Changed settings apply within one round after you save.",
	}
	if fr.w >= twoColMin {
		text = append(text, "The pane on the right follows the cursor: the check or host, and this machine below it.")
	}
	var more []drow
	for _, t := range text {
		more = append(more, wrapRows(t, fr.cw(), sDlg)...)
	}
	if len(rows)+len(more)+1 <= fr.ih { // a low terminal gets the keys only
		rows = append(rows, line("", sDlg))
		rows = append(rows, more...)
	}
	fr.lines(rows)
}

const sKey2 = sDtitle
