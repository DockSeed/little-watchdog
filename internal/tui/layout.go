// SPDX-FileCopyrightText: the little-watchdog contributors
// SPDX-License-Identifier: MIT

package tui

import (
	"cmp"
	"fmt"
	"io"
	"strings"
	"time"
)

// twoColMin is the terminal width from which the list and its side pane stand side by side.
// The list needs 46 columns (mark, a name, the last result) and the pane 52 (labels, a form
// field of 40), plus the separator: 99. Below it the list takes the whole width.
const twoColMin = 100

// splitW divides a two-column width into the list and the pane (the separator takes one column):
// 45 % for the list, between 46 and 90 columns.
func splitW(w int) (lw, rw int) {
	lw = min(max(w*45/100, 46), 90)
	return lw, w - lw - 1
}

type kv struct{ key, word string }

// frame is one rectangle of the canvas; all coordinates are canvas cells.
type frame struct {
	cv         *canvas
	th         theme
	w, h       int // the terminal
	ix, iy, iw int // this area
	ih         int
}

func (m *model) render(out io.Writer) {
	w, h := m.size()
	cv := newCanvas(w, h)
	fr := &frame{cv: cv, th: m.th, w: cv.w, h: cv.h, ix: 0, iy: 1, iw: cv.w, ih: max(cv.h-4, 1)} // header above, hints and keys below
	now := time.Now()
	var hint string
	var keys []kv
	if m.scr == scWelcome {
		m.drawWelcome(fr)
		keys = []kv{{"Enter", "add a check"}, {"Esc", "skip"}}
	} else {
		hint, keys = m.drawView(fr, now)
	}
	m.drawChrome(fr, m.crumb(), hint, keys, now)
	if f := cv.emit(m.th); f != m.last {
		m.last = f
		io.WriteString(out, f)
	}
}

// busy: something other than the check under the cursor has the side pane (a narrow terminal: the view).
func (m *model) busy(twoCol bool) bool {
	return m.cf != nil || m.help || m.dk == dDetails && !twoCol || m.dk != dNone && m.dk != dDetails
}

// drawView draws the list, and the pane beside it when the terminal is wide enough or
// something has to be shown in place of the list when it is not.
func (m *model) drawView(fr *frame, now time.Time) (string, []kv) {
	twoCol := fr.w >= twoColMin
	busy := m.busy(twoCol)
	var hint string
	var keys []kv
	list, pane := *fr, *fr
	if twoCol {
		lw, rw := splitW(fr.iw)
		list.iw, pane.ix, pane.iw = lw, fr.ix+lw, rw
		pane.ix++
		for y := 0; y < fr.ih; y++ {
			fr.cv.text(fr.ix+lw, fr.iy+y, fr.th.g.v, sBox)
		}
	}
	if twoCol || !busy {
		hint = m.drawList(&list, now)
		if twoCol && !m.snap.stale && len(m.snap.es) > 0 && m.tgTrouble() == "" { // the pane beside the list says it
			hint = ""
		}
		keys = m.listKeys(twoCol)
	}
	switch {
	case busy:
		hint, keys = m.drawBusy(&pane)
	case twoCol:
		m.drawDetails(&pane, now)
	}
	if m.note != "" && !busy {
		hint = m.note
	}
	return hint, keys
}

// listKeys is the key line of the list: the keys stand where they work.
func (m *model) listKeys(twoCol bool) []kv {
	ks := []kv{{m.th.g.updown, "move"}}
	if !twoCol {
		ks = append(ks, kv{"Enter", "details"})
	}
	return append(ks, kv{"a", "add"}, kv{"e", "edit"}, kv{"d", "remove"}, kv{"m", "menu"}, kv{"?", "help"}, kv{"q", "quit"})
}

// crumb is the one title of the view: where in the program the user is.
func (m *model) crumb() string {
	if m.scr == scWelcome {
		return "Welcome"
	}
	tail := ""
	switch {
	case m.help:
		tail = "Help"
	case m.cf != nil:
		tail = m.cf.title
	case m.dk == dDetails:
		tail = "Details"
	case m.dk == dPick:
		tail = "Add check"
	case m.dk == dMenu:
		tail = "Menu"
	case m.dk == dForm && m.form != nil && m.form.title != m.flow:
		tail = m.flow + " " + m.th.g.arrow + " " + m.form.title
	case m.dk != dNone:
		tail = m.flow
	}
	if tail == "" {
		return "Status"
	}
	return "Status " + m.th.g.arrow + " " + tail
}

// drawBusy draws what has the pane: a question, the help, a mask, a result or the menu.
func (m *model) drawBusy(fr *frame) (string, []kv) {
	var hint string
	var keys []kv
	switch {
	case m.cf != nil:
		m.drawConfirm(fr)
		return "", []kv{{"Tab", "next button"}, {"Enter", "choose"}, {"Esc", "cancel"}}
	case m.help:
		m.drawHelp(fr)
		return "", []kv{{"Esc", "back"}}
	}
	switch m.dk {
	case dPick:
		hint, keys = m.drawPick(fr)
	case dForm:
		hint, keys = m.drawForm(fr)
	case dTelegram:
		m.drawTelegram(fr, time.Now())
		hint, keys = fmt.Sprintf("Waiting up to %s for the code.", windowText(m.a.PollWindow)), []kv{{"Esc", "cancel"}}
	case dResult:
		hint, keys = m.drawResult(fr)
	case dMenu:
		hint, keys = m.drawMenu(fr)
	case dNotify:
		hint, keys = m.drawNotify(fr)
	case dDetails:
		m.drawDetails(fr, time.Now())
		keys = []kv{{m.th.g.updown, "previous/next"}, {"e", "edit"}, {"d", "remove"}, {"Esc", "back"}, {"?", "help"}}
		if m.snap.stale { // the pane says the rest
			hint = daemonDown
		}
	}
	return hint, keys
}

func windowText(d time.Duration) string {
	if d == 0 {
		d = 5 * time.Minute
	}
	if d%time.Minute == 0 {
		return plural(int(d/time.Minute), "minute", "minutes")
	}
	return d.String()
}

// drawChrome draws the header bar, the hint bar and the key line around the view.
func (m *model) drawChrome(fr *frame, crumb, hint string, keys []kv, now time.Time) {
	cv, g := fr.cv, fr.th.g
	cv.fill(0, 0, fr.w, 1, sHeadInfo)
	left := cv.text(1, 0, "little-wd", sHead)
	end := left // where the path ends; the host name never covers it
	if crumb != "" {
		end = cv.text(left, 0, "  "+g.arrow+" "+crumb, sHeadInfo)
	}
	var right string
	chip, chipSt := "", sBg
	switch m.mode { // the mode stays in the text; the chip says how the checks are
	case modeExplore:
		right = "explore mode, no changes"
	case modeReadOnly:
		right = "read-only"
	}
	switch {
	case m.scr == scWelcome: // nothing to report before the first check
	case m.snap.stale:
		chip, chipSt = "service not running", sFail
	case m.snap.cfg == nil && m.snap.cfgErr != "":
		chip, chipSt = "config invalid", sFail
	case m.snap.cfg == nil && m.snap.es == nil:
		right = cmp.Or(right, "no state")
	case len(m.snap.es) == 0:
		right = cmp.Or(right, "no results yet")
	case m.snap.bad > 0:
		chip, chipSt = fmt.Sprintf("%d FAIL", m.snap.bad), sFail
	case m.tgTrouble() != "":
		chip, chipSt = m.tgTrouble(), sFail
		if m.snap.cfg.Token == "" || m.snap.cfg.ChatID == 0 {
			chipSt = sWarn
		}
	case func() bool { d, ok := m.snap.dmMeta(); return ok && d.Err != "" }():
		chip, chipSt = "Dead-man ping failing", sFail
	case m.snap.wait > 0: // what the list shows: never "all OK" above a checking line
		chip, chipSt = fmt.Sprintf("%d %s", m.snap.wait, wordChecking), sWarn
		if m.snap.good > 0 {
			chip = fmt.Sprintf("%d %s, %s", m.snap.good, wordOK, chip)
		}
	default:
		chip, chipSt = "all OK", sOK
	}
	// the health chip sits at the right edge on a dark cell; host and plain text left of it
	if chip != "" {
		chip = " " + chip + " "
	}
	if avail := fr.w - left - 3; avail > 0 {
		chip = fit(chip, avail)
		x := fr.w - 1 - len([]rune(chip))
		if chip != "" {
			cv.text(x, 0, chip, chipSt)
			x--
		}
		right = withHost(m.host, right, " "+g.bar+" ", x-end-2)
		if w := x - left - 3; w > 0 && right != "" {
			right = fit(right, w)
			cv.text(x-len([]rune(right)), 0, right, sHeadInfo)
		}
	}
	for i, l := range wrap(hint, max(fr.w-2, 1)) {
		if i < 2 && hint != "" {
			cv.fill(0, fr.h-3+i, fr.w, 1, sHint)
			cv.text(1, fr.h-3+i, l, sHint)
		}
	}
	x, y := 0, fr.h-1
	n := 1
	for _, k := range keys {
		n += len([]rune(k.key)) + len([]rune(k.word)) + 3
	}
	cv.fill(0, y, n, 1, sKeys)
	x = cv.text(x+1, y, "", sKeys)
	for _, k := range keys {
		x = cv.text(x, y, k.key, sKey)
		x = cv.text(x, y, " "+k.word+"  ", sKeys)
	}
}

// withHost puts the host name in front of the note of the header, in space cells. Where both do
// not fit the name is cut, and left out when hardly anything of it would remain.
func withHost(host, note, sep string, space int) string {
	if note != "" {
		note = sep + note
	}
	const minHost = 4 // shorter than this it names nothing
	room := space - len([]rune(note))
	if host == "" || room < min(minHost, len([]rune(host))) {
		return strings.TrimPrefix(note, sep)
	}
	return fit(host, room) + note
}

// row draws one line of this area; the whole width gets style st (the cursor bar when focused).
func (fr *frame) row(i int, st sty) {
	if i >= fr.ih {
		return
	}
	fr.cv.fill(fr.ix, fr.iy+i, fr.iw, 1, st)
}

func (fr *frame) put(i, x int, s string, st sty) int {
	if i >= fr.ih { // never over the hint bar
		return fr.ix + x
	}
	return fr.cv.text(fr.ix+x, fr.iy+i, fit(s, fr.iw-x), st)
}
