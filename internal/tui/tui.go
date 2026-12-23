// SPDX-FileCopyrightText: the little-watchdog contributors
// SPDX-License-Identifier: MIT

package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/DockSeed/little-watchdog/internal/checks"
	"github.com/DockSeed/little-watchdog/internal/config"
	"github.com/DockSeed/little-watchdog/internal/deadman"
	"github.com/DockSeed/little-watchdog/internal/setup"
)

type App struct {
	Path       string
	APIURL     string
	PollWindow time.Duration
	Setup      func() (restore func(), err error) // raw mode on, restorer
	Size       func() (w, h int)
	Winch      <-chan os.Signal
	Tick       time.Duration
	Getenv     func(string) string // default os.Getenv
	Proc       string              // root of /proc for the Status side panel; "" = /proc
}

// screen is the whole view: the check list (with its side pane), or the first-start greeting.
type screen int

const (
	scStatus  screen = iota
	scWelcome        // first start only: greeting and dog, then Add check
)

// dlg is what takes the side pane (the whole view on a narrow terminal), if anything.
// With dNone the pane shows the check under the cursor.
type dlg int

const (
	dNone    dlg = iota
	dDetails     // narrow terminal: the check under the cursor, full size
	dForm
	dTelegram
	dResult
	dPick   // Add check: what to watch
	dMenu   // m: what does not belong to one check
	dNotify // after the first saved check: Telegram or "show here only"
)

// mode says what this user may do with the config.
type mode int

const (
	modeFull     mode = iota
	modeReadOnly      // config readable, directory not writable
	modeExplore       // config missing or not readable
)

var menuItems = []string{"Telegram", "Dead-man's switch", "Settings", "Quit"}

func locked(item string, md mode) bool { return md != modeFull && item != "Quit" }

type kindSpec struct {
	labels []string
	hints  []string
	opts   [][]string     // per label: the choices of a choice field (Left/Right, Space), nil for text
	heads  map[int]string // a heading line above field i
}

// form is a mask with text or choice fields and buttons.
type form struct {
	title  string
	spec   kindSpec
	vals   []string
	pos    []int // caret per field, in runes; atEnd or more means the end
	secret bool  // field 0 is masked; Ctrl-R shows it
	reveal bool
	cur    string // fingerprint of the value in use, shown under the fields
	foot   string // a dim line under the buttons: context, not part of the form
	note   string
	idx    int                         // focus: the fields, then the buttons
	skip   func(i int) bool            // field i is not shown now (and not focused), if set
	mk     *mask                       // Add/Edit check: the kind, the probe and its result
	phase  int                         // mask: phInput, phBusy or phResult
	act    func(f *form, i int) string // Enter on button i, if set
	btns   []string
	err    string
	submit func(f *form) string // error text, or "" when handled
	res    string               // result of the last check, shown in the form
	busy   context.CancelFunc   // set while the form's check runs; Esc calls it
	back   dlg                  // what Esc and Cancel lead to: the list, or the menu it came from
}

// choice: field i is a choice, not text.
func (f *form) choice(i int) bool {
	o := f.spec.opts
	return i < len(o) && o[i] != nil
}

// cycle moves the choice of field i by d.
func (f *form) cycle(i, d int) {
	o := f.spec.opts[i]
	f.vals[i] = o[(slices.Index(o, f.vals[i])+d+len(o))%len(o)]
}

func (f *form) nf() int { return len(f.spec.labels) }
func (f *form) n() int  { return f.nf() + len(f.btns) }

// hidden: field i is not shown now.
func (f *form) hidden(i int) bool { return f.skip != nil && i < f.nf() && f.skip(i) }

// at classifies the focus: 0 field (fi), 1 button (fi).
func (f *form) at() (class, fi int) {
	if f.idx < f.nf() {
		return 0, f.idx
	}
	return 1, f.idx - f.nf()
}

// step moves the focus by d (1 or -1), over the hidden fields, wrapping round if wrap is set.
func (f *form) step(d int, wrap bool) {
	for i := 0; i < f.n(); i++ {
		n := f.idx + d
		if wrap {
			n = (n + f.n()) % f.n()
		}
		if n < 0 || n >= f.n() {
			return
		}
		f.idx = n
		if !f.hidden(n) {
			return
		}
	}
}

const atEnd = 1 << 30

// caret is the edit position of field i, kept inside the text.
func (f *form) caret(i int) int { return min(max(f.pos[i], 0), len([]rune(f.vals[i]))) }

// edit changes field i at the caret: del runes before it (back) or after it (fwd), then ins is put there.
func (f *form) edit(i, back, fwd int, ins string) {
	r, p := []rune(f.vals[i]), f.caret(i)
	lo, hi := max(p-back, 0), min(p+fwd, len(r))
	in := []rune(ins)
	f.vals[i] = string(r[:lo]) + string(in) + string(r[hi:])
	f.pos[i] = lo + len(in)
}

type confirm struct {
	title  string
	lines  []string
	btns   [2]string
	idx    int
	answer func(bool)
	noKeys bool // only Enter on a button answers, not y/n
}

// tgState is the Telegram setup progress shown as a step list.
type tgState struct {
	done  [4]bool
	note  [4]string
	code  string
	bot   string
	until time.Time
}

type model struct {
	a          *App
	ctx        context.Context
	th         theme
	host       string
	file       *config.File
	mode       mode
	scr        screen
	flow       string // breadcrumb after Status: what the side pane is doing
	dk         dlg
	mcur       int    // menu cursor
	scur       int    // list cursor, among the lines it can stand on
	fresh      bool   // no config file at the start: the first saved check is followed by the notifications question
	ncur       int    // notifications question: 0 Telegram, 1 show here only
	nasked     bool   // the question is on screen; before that, the save message alone
	note       string // one line for the hint bar until the next key
	help       bool
	cached     bool // snap holds a parse of cfgText
	cfgText    string
	cfgExplore bool
	stSig      stateSig
	fineSig    stateSig // stat of the fine history file
	last       string   // the frame on the terminal
	form       *form
	pick       int      // Add check: the kind under the cursor
	pickHost   string   // Add check opened on this host: its port is the first kind
	lines      []string // result pane
	cf         *confirm
	tg         *tgState
	snap       snapshot
	sys        sysInfo            // /proc as the side panel last read it
	sysBuf     []byte             // reused for every /proc read
	cancel     context.CancelFunc // set while background work runs
	quit       bool
	ev         chan func(*model)
	done       chan struct{}
}

// dirWritable: can this user create files where path lives (nearest existing parent)?
func dirWritable(path string) bool {
	d := filepath.Dir(path)
	for {
		if _, err := os.Stat(d); err == nil || filepath.Dir(d) == d {
			return syscall.Access(d, 3) == nil // W_OK|X_OK
		}
		d = filepath.Dir(d)
	}
}

func (a *App) getenv() func(string) string {
	if a.Getenv != nil {
		return a.Getenv
	}
	return os.Getenv
}

func (a *App) Loop(ctx context.Context, in io.Reader, out io.Writer) (err error) {
	f, err := config.OpenFile(a.Path)
	md := modeFull
	switch {
	case os.IsPermission(err):
		f, md = &config.File{Path: a.Path}, modeExplore
	case err != nil:
		return err
	case !f.Exists() && !dirWritable(a.Path):
		md = modeExplore
	case !dirWritable(a.Path):
		md = modeReadOnly
	}
	restore, err := a.Setup()
	if err != nil {
		return err
	}
	ctx, stop := context.WithCancel(ctx)
	m := &model{a: a, ctx: ctx, th: newTheme(a.getenv()), file: f, mode: md, ev: make(chan func(*model)), done: make(chan struct{})}
	m.host, _ = os.Hostname()
	defer func() {
		stop()
		close(m.done)
		io.WriteString(out, "\x1b[0m\x1b[?25h\x1b[?1049l")
		restore()
	}()
	io.WriteString(out, "\x1b[?1049h\x1b[?25l")
	m.refresh()
	if !f.Exists() && md == modeFull {
		m.scr, m.flow, m.fresh = scWelcome, "Welcome", true // no config file yet: nobody has set this up
	}
	keys := make(chan Key)
	go readKeys(in, keys, m.done)
	slow := max(a.Tick, 10*time.Millisecond)
	tick := time.NewTicker(slow)
	defer tick.Stop()
	for {
		m.render(out)
		if m.quit {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case k, ok := <-keys:
			if !ok {
				return nil
			}
			m.key(k)
		case fn := <-m.ev:
			fn(m)
		case <-tick.C:
			m.refresh()
		case <-a.Winch:
			m.last = ""
		}
	}
}

// post runs fn on the UI goroutine.
func (m *model) post(fn func(*model)) {
	select {
	case m.ev <- fn:
	case <-m.done:
	}
}

// async runs work in the background; its result runs on the UI goroutine. Esc cancels.
func (m *model) async(work func(ctx context.Context) func(*model)) {
	ctx, cancel := context.WithCancel(m.ctx)
	m.cancel, m.lines = cancel, nil
	if m.dk != dTelegram {
		m.dk = dResult
	}
	go func() {
		defer func() {
			if r := recover(); r != nil {
				m.post(func(*model) { panic(r) }) // re-panic on the UI goroutine so the terminal is restored
			}
		}()
		fn := work(ctx)
		m.post(func(m *model) {
			aborted := ctx.Err() != nil
			m.cancel = nil
			cancel()
			m.dk = dResult
			if aborted { // Esc: no result is acted on, nothing is saved or restarted
				m.logf("Cancelled.")
				return
			}
			fn(m)
		})
	}()
}

func (m *model) logf(format string, a ...any) {
	m.lines = append(m.lines, strings.Split(strings.TrimRight(fmt.Sprintf(format, a...), "\n"), "\n")...)
}

func (m *model) key(k Key) {
	if k.Code == CtrlC {
		m.quit = true
		return
	}
	m.note = ""
	switch {
	case m.help:
		if k.Code == Esc || k.Code == Enter || (k.Code == Rune && k.R == '?') {
			m.help = false
		}
		return
	case m.cf != nil:
		m.confirmKey(k)
		return
	}
	switch m.dk {
	case dForm:
		m.formKey(k)
		return
	case dPick:
		m.pickKey(k)
		return
	case dMenu:
		m.menuKey(k)
		return
	case dNotify:
		m.notifyKey(k)
		return
	case dDetails:
		switch {
		case k.Code == Esc || k.Code == Enter:
			m.dk = dNone
		case k.Code == Rune && (k.R == 'q' || k.R == 'Q'):
		default:
			m.listKey(k)
		}
		return
	case dTelegram, dResult:
		switch {
		case m.cancel != nil:
			if k.Code == Esc || (m.dk == dTelegram && k.Code == Enter) {
				m.cancel()
			}
		default:
			m.dk = dNone
			m.refresh()
		}
		return
	}
	if m.scr == scWelcome {
		m.welcomeKey(k)
		return
	}
	m.listKey(k)
}

// welcomeKey: Enter leads to Add check, Esc to the empty list.
func (m *model) welcomeKey(k Key) {
	switch {
	case k.Code == Enter:
		m.scr = scStatus
		m.addPick("")
	case k.Code == Esc:
		m.scr = scStatus
	}
}

// move applies up/down/j/k/Home/End to cursor c within n items.
func move(k Key, c, n int) int {
	switch {
	case k.Code == Up || (k.Code == Rune && k.R == 'k'):
		return max(c-1, 0)
	case k.Code == Down || (k.Code == Rune && k.R == 'j'):
		return min(c+1, max(n-1, 0))
	case k.Code == Home:
		return 0
	case k.Code == End:
		return max(n-1, 0)
	}
	return c
}

func (m *model) confirmKey(k Key) {
	c := m.cf
	answer := func(yes bool) {
		m.cf = nil
		c.answer(yes)
	}
	switch {
	case k.Code == Rune && c.noKeys:
	case k.Code == Rune && (k.R == 'y' || k.R == 'Y'):
		answer(true)
	case k.Code == Esc || (k.Code == Rune && (k.R == 'n' || k.R == 'N')):
		answer(false)
	case k.Code == Enter:
		answer(c.idx == 0)
	case k.Code == Tab || k.Code == BackTab || k.Code == Left || k.Code == Right || k.Code == Up || k.Code == Down:
		c.idx = 1 - c.idx
	}
}

func (m *model) formKey(k Key) {
	f := m.form
	class, fi := f.at()
	was := f.idx
	defer func() {
		if f.idx != was {
			if c, i := f.at(); c == 0 {
				f.pos[i] = atEnd
			}
		}
	}()
	if f.mk != nil && f.phase != phInput {
		m.maskKey(f, k)
		return
	}
	if f.busy != nil && k.Code != Esc {
		return // a check runs; only Esc (cancel) counts
	}
	switch {
	case k.Code == Esc:
		if f.busy != nil {
			f.busy()
			f.busy = nil
		}
		m.leave(f)
	case k.Code == CtrlR && f.secret:
		f.reveal = !f.reveal
	case k.Code == Up:
		f.step(-1, false)
	case k.Code == Down:
		f.step(1, false)
	case k.Code == Tab:
		f.step(1, true)
	case k.Code == BackTab:
		f.step(-1, true)
	case class == 0 && f.choice(fi) && (k.Code == Left || k.Code == Right || k.Code == Rune && k.R == ' '):
		f.cycle(fi, map[bool]int{true: -1, false: 1}[k.Code == Left])
	case class == 0 && f.choice(fi) && (k.Code == Backspace || k.Code == Del || k.Code == Rune):
		// a choice has no text to edit
	case class == 0 && (k.Code == Left || k.Code == Right || k.Code == Home || k.Code == End):
		f.pos[fi] = map[Code]int{Left: f.caret(fi) - 1, Right: f.caret(fi) + 1, Home: 0, End: atEnd}[k.Code]
	case k.Code == Left || k.Code == Right:
		if class == 1 {
			d := map[bool]int{true: 1, false: -1}[k.Code == Right]
			f.idx = min(max(f.idx+d, f.nf()), f.n()-1)
		}
	case k.Code == Backspace && class == 0:
		f.edit(fi, 1, 0, "")
	case k.Code == Del && class == 0:
		f.edit(fi, 0, 1, "")
	case k.Code == Rune && class == 0:
		f.edit(fi, 0, 0, string(k.R))
	case k.Code == Enter && class == 1 && f.act != nil:
		f.err = f.act(f, fi)
	case k.Code == Enter && class == 1 && fi == len(f.btns)-1:
		m.leave(f)
	case k.Code == Enter && class == 0 && !f.lastField(fi):
		f.step(1, false)
	case k.Code == Enter:
		f.err = f.submit(f)
	}
}

// lastField: no shown field follows field i.
func (f *form) lastField(i int) bool {
	for j := i + 1; j < f.nf(); j++ {
		if !f.hidden(j) {
			return false
		}
	}
	return true
}

// leave closes the form.
func (m *model) leave(f *form) { m.dk = f.back }

func (m *model) newForm(title string, spec kindSpec, btns []string, submit func(*form) string) *form {
	f := &form{title: title, spec: spec, btns: btns, submit: submit, vals: make([]string, len(spec.labels)), pos: make([]int, len(spec.labels))}
	for i := range f.pos {
		f.pos[i] = atEnd
	}
	m.form, m.dk, m.flow = f, dForm, title
	return f
}

// openFrom opens a mask from the menu: Esc leads back there.
func (m *model) openFrom(open func()) {
	open()
	if m.dk == dForm {
		m.form.back = dMenu
	}
}

// denyLocked says why this user may not change anything.
func (m *model) denyLocked(flow string) {
	m.flow, m.dk, m.lines = flow, dResult, []string{needGroup()}
}

func (m *model) telegramForm() {
	m.newForm("Telegram setup", kindSpec{labels: []string{"Bot token"}, hints: []string{"In the Telegram app open the chat @BotFather and send /newbot: your own bot, which sends the messages. Paste its token. The input is hidden."}},
		[]string{"Continue", "Cancel"}, func(f *form) string {
			tok := strings.TrimSpace(f.vals[0])
			if tok == "" && m.snap.cfg != nil {
				tok = m.snap.cfg.Token // empty keeps the current token
			}
			if tok == "" {
				return "Bot token: enter the token"
			}
			m.tg = &tgState{}
			api := m.a.APIURL // set by tests only; the real URL comes from the config file
			if api == "" && m.snap.cfg != nil {
				api = m.snap.cfg.APIURL
			}
			release, perr := config.MarkPairing(m.file.Path) // the daemon pauses its own polling meanwhile
			if perr != nil {
				m.logf("Note: could not write %s (%v); the service may take the /start code before setup does.", config.PairingMarker(m.file.Path), perr)
			}
			o := setup.Options{
				Out: io.Discard, APIURL: api, PollWindow: m.a.PollWindow,
				ReadSecret: func(string) (string, error) { return tok, nil },
				Step: func(s setup.Step) {
					m.post(func(m *model) {
						t := m.tg
						if t == nil || s.N < 1 || s.N > 4 {
							return
						}
						t.done[s.N-1], t.note[s.N-1] = s.Done, s.Note
						if s.Code != "" {
							t.code, t.bot, t.until = s.Code, s.Note, s.Until
						}
					})
				},
				Confirm: func(p string) (bool, error) {
					ch := make(chan bool, 1)
					m.post(func(m *model) {
						m.cf = &confirm{title: "Webhook", btns: [2]string{"Delete webhook", "Cancel"}, answer: func(b bool) { ch <- b },
							lines: []string{"This bot has a webhook. While it is set, the /start code cannot arrive. Deleting it stops whatever uses the webhook today.", "", p}}
					})
					select {
					case b := <-ch:
						return b, nil
					case <-m.ctx.Done():
						return false, m.ctx.Err()
					}
				},
			}
			m.dk = dTelegram
			cfgPath := m.file.Path // read here: the UI goroutine may replace m.file meanwhile
			m.async(func(ctx context.Context) func(*model) {
				token, chat, err := setup.Pair(ctx, o)
				if err == nil {
					config.MarkLinked(cfgPath) // the test message counts as a sent message
				}
				release()
				return func(m *model) {
					m.tg = nil
					if err != nil { // back in the form, on the token field: the next keys are input
						m.form, m.dk, m.flow = f, dForm, f.title
						f.vals[0], f.idx, f.err = "", 0, err.Error()
						return
					}
					tmp := m.file.Clone()
					tmp.Set("TELEGRAM_TOKEN", token)
					tmp.Set("TELEGRAM_CHAT_ID", fmt.Sprint(chat))
					m.commit(tmp)
				}
			})
			return ""
		})
	m.form.secret = true
	if c := m.snap.cfg; c != nil && c.Token != "" {
		m.form.cur = "current: " + checks.TokenFP(c.Token) + " — leave empty to keep it"
	}
}

func (m *model) deadmanForm() {
	ev := every(config.Defaults().DeadmanEvery)
	if c := m.snap.cfg; c != nil {
		ev = m.raw("DEADMAN_EVERY", every(c.DeadmanEvery))
	}
	f := m.newForm("Dead-man's switch", kindSpec{labels: []string{"URL", "Every"},
		hints: []string{"Ping URL of a Healthchecks check. little-wd pings it on a timer; when the pings stop, Healthchecks alerts you, even if this machine is down.", "Time between pings, for example 2m. At least 60s. Set Period in Healthchecks to the same."}},
		[]string{"Save", "Cancel"}, func(f *form) string {
			url := strings.TrimSpace(f.vals[0])
			switch {
			case strings.EqualFold(url, "off"):
				url = ""
			case url == "" && m.snap.cfg != nil:
				url = m.snap.cfg.DeadmanURL // empty keeps the current URL
			}
			tmp := m.file.Clone()
			tmp.Set("DEADMAN_URL", url)
			if !putChanged(tmp, "DEADMAN_EVERY", f.vals[1], ev) {
				return "Every: enter a time, for example 2m"
			}
			if _, err := config.Parse(strings.NewReader(tmp.Text())); err != nil {
				return err.Error()
			}
			m.async(func(ctx context.Context) func(*model) {
				res := "Dead-man's switch off."
				if url != "" {
					res = "Ping OK."
					if err := deadman.New(url, 0, func(string, ...any) {}).Ping(ctx, url); err != nil {
						res = fmt.Sprintf("Ping failed: %v (URL is kept anyway)", err)
					}
				}
				return func(m *model) { m.commit(tmp, res) }
			})
			return ""
		})
	f.secret = true
	f.vals[1] = ev
	f.note = "Pinged once now, then at the time set under Every."
	if c := m.snap.cfg; c != nil && c.DeadmanURL != "" {
		f.spec.hints[0] = "Ping URL of a Healthchecks check. When the pings stop, Healthchecks alerts you. Empty keeps the current URL, type off to switch it off."
		f.cur = "current: " + checks.URLFP(c.DeadmanURL) + " — leave empty to keep it, type off to switch it off"
	}
}

// settingsForm edits how often checks run and when alarms and all-clears go out.
func (m *model) settingsForm() {
	if m.snap.cfg == nil {
		m.flow, m.dk, m.lines = "Settings", dResult, []string{"Config is invalid: " + m.snap.cfgErr}
		return
	}
	c := m.snap.cfg
	keys := []string{"INTERVAL", "FAIL_AFTER", "RECOVER_AFTER", "TIMEOUT", "STATE_IN_RAM"}
	vals := []string{m.raw("INTERVAL", every(c.Interval)), m.raw("FAIL_AFTER", fmt.Sprint(c.FailAfter)),
		m.raw("RECOVER_AFTER", fmt.Sprint(c.RecoverAfter)), m.raw("TIMEOUT", every(c.Timeout)), yesNo(c.StateInRAM)}
	spec := kindSpec{labels: []string{"Check every", "Alarm after", "All-clear after", "Timeout per check", "State in RAM"}, hints: []string{
		"How often every check runs, for example 60s or 5m. At least 10s.",
		"Failed tries in a row before a check shows FAIL and an alarm goes out, for example 3.",
		"Good tries in a row before a FAIL clears and the all-clear goes out, for example 2.",
		"A check that takes longer counts as failed, for example 10s. At most 10m.",
		"yes = keep the state in RAM, no disk writes; a reboot loses the history. no = on disk (default).",
	}, heads: map[int]string{3: "Advanced"}}
	f := m.newForm("Settings", spec, []string{"Save", "Cancel"}, func(f *form) string {
		tmp := m.file.Clone()
		for i, k := range keys {
			if !putChanged(tmp, k, f.vals[i], vals[i]) {
				return spec.labels[i] + ": enter a value"
			}
		}
		if _, err := config.Parse(strings.NewReader(tmp.Text())); err != nil {
			var ce *config.Error
			if errors.As(err, &ce) && ce.Key == "CPU_WINDOW" { // the interval may not exceed the CPU averaging window
				return "Check every: " + strings.TrimSpace(f.vals[0]) + " is too long, at most " + every(c.CPUWindow) + "."
			}
			return err.Error()
		}
		msg := []string{"Settings saved to " + tmp.Path + "."}
		if now, _ := config.Parse(strings.NewReader(tmp.Text())); now != nil && now.StateInRAM != c.StateInRAM {
			msg = append(msg, m.ramSwitchText(now.StateInRAM))
		}
		m.commit(tmp, msg...)
		return ""
	})
	copy(f.vals, vals)
	f.note = "New values apply from the next round."
	if ft := m.snap.foot; ft != nil && !m.snap.stale { // what the service itself costs: a dim line under the buttons
		f.foot = footLine(ft, c.StateInRAM)
	}
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// ramSwitchText is the one sentence on what the switch costs.
func (m *model) ramSwitchText(ram bool) string {
	if !ram {
		return "The state is back on disk: it survives a reboot, at about 6 writes an hour."
	}
	t := "The state now lives in RAM, no disk writes. A service restart keeps it; a reboot loses the history and the \"since\" times, and may repeat an alarm."
	if dir := filepath.Dir(config.RAMStateFile()); !m.daemonDown() {
		if _, err := os.Stat(dir); err != nil {
			t += " " + dir + " is missing: the installed unit file has no RuntimeDirectory=, so update the package first."
		}
	}
	return t
}

// putChanged writes key only if v (trimmed) differs from what the form showed; false if v is empty.
func putChanged(f *config.File, key, v, cur string) bool {
	v = strings.TrimSpace(v)
	if v != cur {
		f.Put(key, v)
	}
	return v != ""
}

// raw is key as written in the config file, else def: the form shows what the file says.
func (m *model) raw(key, def string) string {
	if v, ok := m.file.Get(key); ok && v != "" {
		return v
	}
	return def
}

func needGroup() string { return config.NeedGroupText() }

// daemonDown: the config is valid, but the daemon has not written a heartbeat lately.
func (m *model) daemonDown() bool {
	c := m.snap.cfg
	if c == nil {
		return false
	}
	_, stale := daemonAge(c, time.Now())
	return stale
}

// commit saves tmp as the new config and tells the user how the daemon picks it up; false if
// nothing was saved.
func (m *model) commit(tmp *config.File, msg ...string) bool {
	m.dk = dResult
	for _, s := range msg {
		m.logf("%s", s)
	}
	if err := tmp.Save(); err != nil {
		m.logf("Cannot write %s: %v", tmp.Path, err)
		if os.IsPermission(err) {
			m.logf("%s", needGroup())
		}
		return false
	}
	down := m.daemonDown() // by the state file the daemon writes now, not the one the new config names
	m.file = tmp
	m.refresh()
	if down {
		m.logf("Saved. The service does not seem to run (no recent heartbeat): sudo systemctl start little-watchdog.")
		return true
	}
	within := "one round"
	if c := m.snap.cfg; c != nil {
		within = every(c.Interval)
	}
	m.logf("Saved. The service applies it within %s.", within)
	return true
}

// afterAdd follows a saved Add check: the first one of a fresh start is followed by the one
// question about notifications. The config file exists from now on, so the question is never
// asked again; the answer "show here only" needs no entry of its own.
func (m *model) afterAdd(saved bool) {
	if !saved || !m.fresh {
		return
	}
	m.fresh = false
	if c := m.snap.cfg; c == nil || !tgOff(c) {
		return
	}
	m.dk, m.flow, m.ncur, m.nasked = dNotify, "Notifications", 1, false
}

// notifyKey: the question after the first check.
func (m *model) notifyKey(k Key) {
	if !m.nasked { // first the save message alone: a reflex Enter on it decides nothing
		switch {
		case k.Code == Esc:
			m.dk = dNone
		case k.Code == Enter:
			m.nasked = true
		}
		return
	}
	m.ncur = move(k, m.ncur, 2)
	switch {
	case k.Code == Esc:
		m.dk = dNone
	case k.Code == Enter:
		m.dk = dNone
		if m.ncur == 0 {
			m.telegramForm()
		}
	}
}

// drawNotify draws what the save said; after Enter, the question on its own.
func (m *model) drawNotify(fr *frame) (string, []kv) {
	w := fr.cw()
	var rows []drow
	if !m.nasked {
		for _, l := range m.lines {
			rows = append(rows, wrapRows(l, w, sDlg)...)
		}
		fr.lines(rows)
		return "Next: one optional question, how you want to hear about failures.", []kv{{"Enter", "continue"}, {"Esc", "skip"}}
	}
	rows = append(rows, line("How do you want to hear about failures?", sDbold), line("", sDlg))
	opts := []struct { // one about per paragraph: the command stands on a line of its own, unbroken
		name   string
		abouts []string
	}{
		{"Set up Telegram", []string{"A message on your phone when a check fails, sent through the Telegram app (free). The next screen says what you need; it takes a few minutes."}},
		{"No, show here only", []string{"Nothing is sent. A failed check shows as FAIL in this list, and the service writes it to its log:", "journalctl -u little-watchdog", "Telegram can be added later: m, Telegram."}},
	}
	for i, o := range opts {
		st, mk := sDlg, fr.th.g.radOff
		if i == m.ncur {
			st, mk = sBtnOn, fr.th.g.radOn
		}
		rows = append(rows, drow{segs: []seg{{mk + " " + o.name, st}}})
		for _, a := range o.abouts {
			for _, l := range wrap(a, w-4) {
				rows = append(rows, drow{segs: []seg{{"    " + l, sDdim}}})
			}
		}
	}
	fr.lines(rows)
	return "Optional. Both ways work; nothing is asked again.", []kv{{fr.th.g.updown, "move"}, {"Enter", "choose"}, {"Esc", "skip"}}
}
