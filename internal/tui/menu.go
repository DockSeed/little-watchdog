// SPDX-FileCopyrightText: the little-watchdog contributors
// SPDX-License-Identifier: MIT

package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/DockSeed/little-watchdog/internal/checks"
	"github.com/DockSeed/little-watchdog/internal/config"
	"github.com/DockSeed/little-watchdog/internal/state"
)

// The menu (key m) holds what does not belong to one check: how alarms get out, the settings,
// quit. It shows in the side pane, or as a view of its own on a narrow terminal.

// menuVal is the live value next to a menu item (it needs no network) and its colour (sBg = plain).
func (m *model) menuVal(it string) (string, sty) {
	c := m.snap.cfg
	if it == "Quit" {
		return "", sBg
	}
	if m.mode == modeExplore {
		return "locked, see the hint below", sBg
	}
	if c == nil {
		return m.snap.cfgErr, sFail
	}
	switch it {
	case "Settings":
		return fmt.Sprintf("every %s, alarm after %d, all-clear after %d", every(c.Interval), c.FailAfter, c.RecoverAfter), sBg
	case "Telegram":
		return m.telegramValue(c, time.Now())
	case "Dead-man's switch":
		return m.deadmanValue(c, time.Now())
	}
	return "", sBg
}

// dmMeta is the daemon's dead-man record, if it belongs to the URL in the config.
func (s *snapshot) dmMeta() (state.Deadman, bool) {
	return s.dm, s.cfg != nil && s.cfg.DeadmanURL != "" && s.dm.URLFP == checks.URLFP(s.cfg.DeadmanURL)
}

func (m *model) deadmanValue(c *config.Config, now time.Time) (string, sty) {
	d, mine := m.snap.dmMeta()
	ev := "every " + every(c.DeadmanEvery)
	switch {
	case c.DeadmanURL == "":
		return "off", sBg
	case m.snap.stale:
		return "service not running", sFail
	case mine && d.Err != "":
		return fmt.Sprintf("last ping failed %s: %s", clock(d.ErrSince, now), d.Err), sFail
	case mine && !d.LastOKAt.IsZero():
		return ev + ", last ping " + clock(d.LastOKAt, now), sBg
	}
	return ev + ", no ping yet", sBg
}

func (m *model) telegramValue(c *config.Config, now time.Time) (string, sty) {
	s := &m.snap
	switch err := s.tgErr(); {
	case tgOff(c):
		return "off: alarms show here and in the journal", sBg
	case c.TelegramGap() == "TELEGRAM_CHAT_ID":
		return "token set, chat not paired: no messages are sent. Enter pairs it.", sWarn
	case c.TelegramGap() != "":
		return c.TelegramGap() + " missing: no messages are sent", sWarn
	case s.pairing:
		return "pairing in progress", sBg
	case s.stale:
		return "linked, service not running", sFail
	case err != "" && s.pending > 0:
		return fmt.Sprintf("%d waiting: not reachable since %s", s.pending, clock(s.tg.ErrSince, now)), sFail
	case err != "":
		return "last send failed " + clock(s.errAt(), now), sFail
	case s.up.Conflict == state.ConflictWebhook:
		return "a webhook is set for this bot: /status does not work", sFail
	case s.up.Conflict != "":
		return "another program uses this bot: /status does not work", sFail
	case s.tgOld() && !s.tgLast().IsZero():
		return "linked, last message " + clock(s.tgLast(), now) + "; a send failed " + clock(s.errAt(), now), sWarn
	case !s.tgLast().IsZero():
		return "linked, last message " + clock(s.tgLast(), now), sBg
	case s.tgOld():
		return "linked, a send failed " + clock(s.errAt(), now) + ", none since", sWarn
	}
	return "linked, nothing sent yet", sBg
}

// tgTrouble is the short text of a Telegram that is set up and does not work: half set up, not
// reachable, or without /status. "" when Telegram works or is off on purpose; off is no trouble.
func (m *model) tgTrouble() string {
	c := m.snap.cfg
	switch {
	case c == nil:
		return ""
	case c.TelegramGap() == "TELEGRAM_CHAT_ID":
		return "Telegram not paired"
	case c.TelegramGap() == "TELEGRAM_TOKEN":
		return "Telegram token missing"
	case c.Token == "":
		return ""
	case m.snap.tgErr() != "":
		return "Telegram not reachable"
	case m.snap.up.Conflict != "":
		return "/status not working"
	}
	return ""
}

// tgTroubleLine is the sentence under the list while Telegram is set up and does not work: the
// alarms do not arrive, so it stays in view whatever the cursor is on. "" otherwise.
func (m *model) tgTroubleLine(now time.Time) string {
	c, s := m.snap.cfg, &m.snap
	switch {
	case c == nil || m.tgTrouble() == "":
		return ""
	case c.TelegramGap() == "TELEGRAM_CHAT_ID":
		return "Telegram: token set, chat not paired, so no messages are sent. Menu m, Telegram pairs it."
	case c.TelegramGap() != "":
		return "Telegram: " + c.TelegramGap() + " is missing, so no messages are sent. Menu m, Telegram."
	case s.tgErr() != "":
		waiting := ""
		if s.pending > 0 {
			waiting = fmt.Sprintf(", %s waiting", plural(s.pending, "message", "messages"))
		}
		return "Telegram not reachable since " + clock(s.tg.ErrSince, now) + waiting + ". Menu m, Telegram."
	}
	return "/status does not work: a webhook or another program uses this bot. Menu m, Telegram."
}

// tgOff: Telegram is not set up, which is a way to run, not a fault.
func tgOff(c *config.Config) bool { return c.Token == "" && c.ChatID == 0 }

var about = map[string]string{
	"Telegram":          "A message on your phone when a check fails. Needs a bot token from @BotFather; your chat is paired with a one-time code.",
	"Dead-man's switch": "Pings a Healthchecks URL at a set interval. When the pings stop, that service tells you: the watchdog or its machine is down.",
	"Settings":          "How often the checks run, and after how many rounds an alarm or all-clear goes out.",
	"Quit":              "Leave the program.",
}

func (m *model) menuKey(k Key) {
	m.mcur = move(k, m.mcur, len(menuItems))
	switch {
	case k.Code == Esc || k.Code == Rune && (k.R == 'm' || k.R == 'M'):
		m.dk = dNone
	case k.Code == Rune && k.R == '?':
		m.help = true
	case k.Code == Enter:
		it := menuItems[m.mcur]
		m.dk = dNone
		if locked(it, m.mode) {
			m.denyLocked(it)
			return
		}
		switch it {
		case "Settings":
			m.openFrom(m.settingsForm)
		case "Telegram":
			m.openFrom(m.telegramForm)
		case "Dead-man's switch":
			m.openFrom(m.deadmanForm)
		case "Quit":
			m.askQuit()
		}
	}
}

// drawMenu draws the items with their live values.
func (m *model) drawMenu(fr *frame) (string, []kv) {
	w, lw := max(fr.iw-2, 20), 20
	var rows []drow
	at := 0 // row of the cursor
	for i, it := range menuItems {
		if i == 0 {
			rows = append(rows, line("Notifications", sCat))
		}
		if it == "Settings" {
			rows = append(rows, line("", sBg))
		}
		lab := sRowBold
		if locked(it, m.mode) {
			lab = sRowDim
		}
		if i == m.mcur {
			at, lab = len(rows), sFocus
			if locked(it, m.mode) {
				lab = sFocusDim
			}
		}
		text, vs := m.menuVal(it)
		if i == m.mcur {
			vs = sFocus
		}
		indent := "  "
		if i > 1 {
			indent = ""
		}
		vl := wrap(text, max(w-lw-len(indent), 10))
		rows = append(rows, drow{segs: []seg{{fmt.Sprintf("%s%-*s", indent, lw, it), lab}, {vl[0], vs}}})
		for _, l := range vl[1:] {
			rows = append(rows, drow{segs: []seg{{strings.Repeat(" ", lw+len(indent)), sBg}, {l, vs}}})
		}
	}
	fr.row(at, sFocus) // the cursor bar goes under the text
	fr.lines(rows)
	return m.menuHint(), []kv{{fr.th.g.updown, "move"}, {"Enter", "open"}, {"Esc", "back"}, {"?", "help"}}
}

// menuHint is the line under the cursor's item.
func (m *model) menuHint() string {
	it := menuItems[m.mcur]
	if m.mode != modeFull && locked(it, m.mode) {
		return strings.ToUpper(needGroup()[:1]) + needGroup()[1:] + "."
	}
	if m.snap.cfg == nil && m.snap.cfgErr != "" && it != "Quit" {
		return "Fix " + m.file.Path + ": " + m.snap.cfgErr
	}
	switch {
	case it == "Telegram" && m.snap.up.Conflict != "" && !m.snap.stale:
		return "Telegram hands messages to one reader only: a webhook or another program has this bot. Use one bot per machine: ask @BotFather for another with /newbot."
	case it == "Telegram" && m.snap.cfg != nil && tgOff(m.snap.cfg):
		return "Optional. " + about[it]
	case it == "Telegram" && m.snap.cfg != nil && m.snap.cfg.TelegramGap() != "":
		return about[it]
	case it == "Telegram" && m.snap.cfg != nil:
		return "Linked: " + checks.TokenFP(m.snap.cfg.Token) + ", chat " + fmt.Sprint(m.snap.cfg.ChatID) + ". " + about[it]
	case it == "Dead-man's switch" && m.snap.cfg != nil && m.snap.cfg.DeadmanURL != "":
		return "Pinging " + checks.URLFP(m.snap.cfg.DeadmanURL) + ". " + about[it]
	}
	return about[it]
}

// footLine is what the daemon costs, from its last state write. With the state in RAM
// there are no disk writes to count: the line says so instead of "0 disk writes/h".
func footLine(f *state.Footprint, ram bool) string {
	up := f.At.Sub(f.Started)
	s := "little-wd: " + ramText(f) + " RAM"
	if up >= time.Minute {
		s += fmt.Sprintf(" · %.1f%% CPU", f.CPUSec/up.Seconds()*100)
	}
	if ram {
		return s + " · state in RAM, no disk writes · up " + upText(up)
	}
	return s + " · " + writesText(f, "disk write", "disk writes") + " · up " + upText(up)
}

func upText(d time.Duration) string {
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h", int(d.Hours()))
	}
	return fmt.Sprintf("%d d", int(d.Hours()/24))
}
