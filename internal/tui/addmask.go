// SPDX-FileCopyrightText: the little-watchdog contributors
// SPDX-License-Identifier: MIT

package tui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/DockSeed/little-watchdog/internal/checks"
	"github.com/DockSeed/little-watchdog/internal/config"
)

// Add check and Edit check: pick what to watch, fill a short mask, probe, then Save or Discard.

type maskKind int

const (
	mHost    maskKind = iota // one address: ping and/or several TCP ports
	mTCP                     // a host and its ports
	mHTTP                    // a web address
	mPing                    // an address
	mAlive                   // Edit only: a HOST_ check, a port that answers or refuses
	mMachine                 // this machine: CPU, memory, disk, temperature
)

// phases of a mask: typing, the probe runs, the probe's result waits for Save or Discard.
const (
	phInput = iota
	phBusy
	phResult
)

const maxPorts = 20 // one Add check; a longer list is a mistake, not a wish

type pickItem struct {
	name, about string
	kind        maskKind
	host        string // set: the mask opens with this address filled in
}

// The abouts say in everyday words when to pick a kind, with an example. A device comes first:
// that is what someone with a first home server wants to watch.
var pickItems = []pickItem{
	{name: "Host", about: "a device (NAS, Pi, router): is it on, and do its services answer? Example: nas.lan with ports 22 and 443. Not sure? Take this.", kind: mHost},
	{name: "TCP port", about: "one service of a device, by its port. Example: nas.lan:22 (SSH)", kind: mTCP},
	{name: "HTTP(S)", about: "a web page or web interface. Example: http://nas.lan:8080", kind: mHTTP},
	{name: "Ping", about: "only whether a device is reachable at all. Example: 192.168.1.10", kind: mPing},
	{name: "This machine: built-in checks", about: "CPU, memory, disk and temperature of the computer little-wd runs on. Already on; here you switch them off or choose disks.", kind: mMachine},
}

// Choices of the masks; the first one is the default.
var (
	aliveOpts  = []string{"Ping", "TCP port", "none"}
	statusOpts = []string{"any answer counts", "status must be 2xx"}
	oldRule    = "200-399, no redirect" // a line from before mode= existed: kept as it is
)

type maskDef struct {
	name          string
	labels, hints []string
	opts          [][]string
	nameAt        int // index of the Name field
}

func defOf(k maskKind) maskDef {
	const nameHint = "Optional. Shown in the list and in Telegram messages. With several ports: NAS 22, NAS 80."
	switch k {
	case mHost:
		return maskDef{name: "Host", nameAt: 1,
			labels: []string{"Address", "Name", "Up check", "Up port", "TCP ports"},
			opts:   [][]string{nil, nil, aliveOpts, nil, nil},
			hints: []string{
				"One IP address or host name, for example 192.168.1.10 or nas.lan. No port here.",
				nameHint,
				"How to tell the host is up: Ping, a TCP port for a host that blocks ping (open or refused both count), or none. Left/Right or Space chooses.",
				"The one port to try, for example 22. It counts as up when it opens or refuses.",
				"Optional. The services to watch, by port number, with commas: 22 is SSH, 80 and 443 a web page, 445 Windows shares. One check per port.",
			}}
	case mTCP:
		return maskDef{name: "TCP port", nameAt: 2,
			labels: []string{"Address", "Ports", "Name"},
			hints: []string{
				"A host name or IP address. host:22,80 works too, with the ports after it.",
				"Port numbers with commas, for example 22 (SSH), 80 and 443 (web page). One check per port: OK when the port answers.",
				nameHint,
			}}
	case mHTTP:
		return maskDef{name: "HTTP(S)", nameAt: 1,
			labels: []string{"URL", "Name", "Status", "Page must contain"},
			opts:   [][]string{nil, nil, statusOpts, nil},
			hints: []string{
				"A web address, for example https://example.org/health. Redirects are followed.",
				"Optional. Shown in the list and in Telegram messages.",
				"Any answer counts: all but server errors (5xx). Must be 2xx: only success. Left/Right or Space chooses.",
				"Optional text the page must have, for example \"status\":\"ok\". Empty: the text is not checked.",
			}}
	case mAlive:
		return maskDef{name: "Host up via TCP port", nameAt: 2,
			labels: []string{"Address", "Port", "Name"},
			hints: []string{
				"A host name or IP address.",
				"The one port to try, for example 22. It counts as up when it opens or refuses.",
				nameHint,
			}}
	}
	return maskDef{name: "Ping", nameAt: 1,
		labels: []string{"Address", "Name"},
		hints: []string{
			"One IP address or host name, for example 192.168.1.10 or nas.lan. For a port use TCP port.",
			"Optional. Shown in the list and in Telegram messages.",
		}}
}

// mask is the state of an Add or Edit form beyond its fields.
type mask struct {
	kind  maskKind
	edit  *editTarget // nil: Add
	pl    *plan       // set once the probe ran
	lines []string    // one result line per check
	bad   []bool
	note  string // what the user should know before Save
	sugg  string // Edit: a name that fits the new target again, offered as "Rename and save"
	dup   bool   // the target is watched already
}

type editTarget struct {
	key  string
	spec config.CheckSpec
}

type planItem struct {
	w         config.Watch
	name, key string
	c         checks.Check
}

type plan struct {
	items   []planItem
	tmp     *config.File
	timeout time.Duration
}

// addPick opens the list "What do you want to watch?". With host, one more port of that host
// is the first choice, so a and Enter lead to its port form.
func (m *model) addPick(host string) {
	m.pick, m.pickHost = 0, host
	m.dk, m.flow = dPick, "Add check"
}

// picks is the list of kinds, headed by the port of the host Add check was opened on.
func (m *model) picks() []pickItem {
	if m.pickHost == "" {
		return pickItems
	}
	here := pickItem{name: "TCP port on " + m.pickHost, about: "one more service of this device, e.g. 22 (SSH) or 443 (web page)", kind: mTCP, host: m.pickHost}
	return append([]pickItem{here}, pickItems...)
}

func (m *model) pickKey(k Key) {
	items := m.picks()
	m.pick = move(k, m.pick, len(items))
	switch {
	case k.Code == Esc:
		m.dk = dNone
	case k.Code == Enter:
		it := items[m.pick]
		f := m.openMask(it.kind)
		if it.host != "" { // the address is known: the caret starts on the ports
			f.vals[0], f.pos[0] = addrOf(it.host), atEnd
			f.idx = 1
		}
	}
}

// openMask opens the mask of one kind to add a check; Esc and Discard lead back to the list.
func (m *model) openMask(k maskKind) *form {
	if k == mMachine {
		return m.machineForm()
	}
	d := defOf(k)
	f := m.newForm(d.name, kindSpec{labels: d.labels, hints: d.hints, opts: d.opts}, nil, m.maskProbe)
	m.flow = "Add check"
	f.act = m.maskAct
	if k == mHost { // the port belongs to Up check: TCP port only
		f.skip = func(i int) bool { return i == 3 && f.vals[2] != aliveOpts[1] }
	}
	f.mk = &mask{kind: k}
	for i, o := range d.opts {
		if o != nil {
			f.vals[i] = o[0]
		}
	}
	f.setPhase(phInput)
	return f
}

// addHere opens Add check from the list. Every kind is offered on every line; on a host or a
// check with an address the first choice is one more port of that host.
func (m *model) addHere() {
	if locked("Add check", m.mode) {
		m.denyLocked("Add check")
		return
	}
	host := ""
	if r, ok := m.cur(); ok {
		host = r.host
	}
	if e, ok := m.curEnt(); ok {
		if s, ok := m.target(e); ok {
			host = hostOf(s.Target)
		}
	}
	m.addPick(host)
}

// editCheck opens the mask for the check under the cursor, filled in; on an own-host check the
// limit. A check the mask cannot show without losing something is left to the file.
func (m *model) editCheck() {
	deny := func(lines ...string) {
		m.flow, m.dk, m.lines = "Edit check", dResult, lines
	}
	if locked("Edit check", m.mode) {
		m.denyLocked("Edit check")
		return
	}
	e, ok := m.curEnt()
	if !ok {
		if len(m.snap.sel) > 0 {
			m.note = "A host only groups its checks. Select one of its checks to edit it."
		}
		return
	}
	if isMachine(e) {
		if m.snap.cfg == nil {
			deny("Config is invalid: " + m.snap.cfgErr)
			return
		}
		for _, sc := range sysChecks(m.snap.cfg) {
			if sc.typ == e.Type {
				m.sysForm(sc)
			}
		}
		return
	}
	s, ok := m.target(e)
	if !ok {
		m.note = cmp.Or(e.Name, e.ID) + " is not in the config, there is nothing to edit."
		return
	}
	key := keyOf(s)
	raw, has := m.file.Get(key)
	if cfg, err := config.Parse(strings.NewReader(key + "=" + raw + "\n")); !has || err != nil || len(cfg.Warnings) > 0 {
		deny(s.Shown()+": the form cannot show this line without losing part of it.", "Edit "+key+" in "+m.file.Path+" instead.")
		return
	}
	k := map[string]maskKind{"ping": mPing, "tcp": mTCP, "host": mAlive, "http": mHTTP}[s.Type]
	f := m.openMask(k)
	f.mk.edit = &editTarget{key: key, spec: s}
	m.flow = "Edit check"
	set := func(i int, v string) { f.vals[i], f.pos[i] = v, atEnd }
	d := defOf(k)
	host, port := s.Target, ""
	if h, p, err := net.SplitHostPort(s.Target); err == nil {
		host, port = h, p
	}
	switch k {
	case mPing:
		set(0, s.Target)
	case mTCP, mAlive:
		set(0, addrOf(host))
		set(1, port)
	case mHTTP:
		set(0, s.Target)
		set(2, map[string]string{config.ModeLenient: statusOpts[0], config.ModeStrict: statusOpts[1], "": oldRule}[s.Mode])
		set(3, s.Contains)
		f.spec.opts = [][]string{nil, nil, statusOpts, nil}
		if s.Mode == "" {
			f.spec.opts[2] = append(slices.Clone(statusOpts), oldRule)
		}
	}
	set(d.nameAt, s.Shown())
	f.spec.hints[d.nameAt] = "Shown in the list and in Telegram messages. A new name makes a new check, with an empty history."
	f.note = "Checked again first; nothing changes until Save."
	f.idx = d.nameAt
}

// setPhase switches between typing, running and the result, with the buttons of each.
func (f *form) setPhase(p int) {
	f.phase = p
	switch p {
	case phInput:
		f.btns, f.res = []string{"Check", "Cancel"}, ""
		f.idx = 0
	case phBusy:
		f.btns = nil
	case phResult:
		f.btns = []string{"Save", "Back", "Discard"}
		if f.mk.failed() > 0 {
			f.btns = []string{"Back", "Save anyway", "Discard"}
		}
		if f.mk.sugg != "" { // next to the button that saves
			at := slices.IndexFunc(f.btns, func(b string) bool { return strings.HasPrefix(b, "Save") })
			f.btns = slices.Insert(f.btns, at+1, "Rename and save")
		}
		f.idx = f.nf()
		if f.mk.dup { // do not save a double by an Enter in passing
			f.idx += slices.Index(f.btns, "Back")
		}
	}
}

func (k *mask) failed() (n int) {
	for _, b := range k.bad {
		if b {
			n++
		}
	}
	return
}

// maskErr is a mistake in field at.
type maskErr struct {
	at  int
	err error
}

func (e *maskErr) Error() string { return e.err.Error() }

func (m *model) maskPlan(f *form) (*plan, error) {
	d := defOf(f.mk.kind)
	at := func(i int, err error) error { return &maskErr{i, fmt.Errorf("%s: %w", d.labels[i], err)} }
	v := func(i int) string { return strings.TrimSpace(f.vals[i]) }
	for i := range f.vals {
		if checks.Clean(f.vals[i]) != f.vals[i] { // line breaks, tabs, ESC and other control or hidden characters
			return nil, at(i, errors.New("no line breaks, tabs or control characters here"))
		}
	}
	var ws []config.Watch
	var err error
	switch f.mk.kind {
	case mHost:
		ws, err = hostWatches(f, v)
	case mTCP:
		ws, err = tcpWatches(v(0), v(1))
	case mAlive:
		var ps []int
		if ps, err = config.ParsePorts(v(1)); err == nil && len(ps) != 1 {
			err = errors.New("one port per check")
		}
		if err != nil {
			return nil, at(1, err)
		}
		h, herr := bareHost(v(0), "the port goes in the Port field")
		if herr != nil {
			return nil, at(0, herr)
		}
		var w config.Watch
		if w, err = config.HostWatch(h, ps[0]); err == nil {
			ws = []config.Watch{w}
		}
	case mHTTP:
		u := v(0)
		if u != "" && !strings.Contains(u, "://") {
			u = "http://" + u
		}
		mode := map[string]string{statusOpts[0]: config.ModeLenient, statusOpts[1]: config.ModeStrict, oldRule: ""}[f.vals[2]]
		var w config.Watch
		if w, err = config.HTTPWatch(u, cmp.Or(mode, config.ModeLenient), v(3)); err == nil {
			if f.vals[2] == oldRule {
				w.Mode = ""
			}
			ws = []config.Watch{w}
		}
	case mPing:
		h, herr := bareHost(v(0), "for a port, Esc and choose TCP port")
		if herr != nil {
			return nil, at(0, herr)
		}
		var w config.Watch
		if w, err = config.PingWatch(h); err == nil {
			ws = []config.Watch{w}
		}
	}
	if err != nil {
		var me *maskErr
		if errors.As(err, &me) {
			return nil, at(me.at, me.err)
		}
		return nil, at(0, err)
	}
	return m.planOf(f, ws, v(d.nameAt))
}

// bareHost is a host or IP address with nothing else; other says where a port belongs, if one was typed.
func bareHost(s, other string) (string, error) {
	switch {
	case s == "":
		return "", errors.New("type an IP address or host name, for example 192.168.1.10 or nas.lan")
	case strings.Contains(s, "://") || strings.Contains(s, "/"):
		return "", errors.New("a web address goes under HTTP(S)")
	}
	if _, _, err := net.SplitHostPort(s); err == nil {
		return "", errors.New("no port in the address: " + other)
	}
	return strings.TrimSuffix(strings.TrimPrefix(s, "["), "]"), nil
}

// tcpWatches reads the address and the ports field of the TCP mask: host:22,80 in the
// address, or the host there and the ports in their own field (index 1), not both.
func tcpWatches(addr, ports string) ([]config.Watch, error) {
	const at = 1
	if addr == "" {
		return nil, &maskErr{0, errors.New("type an IP address or host name, for example 192.168.1.10 or nas.lan")}
	}
	ws, err := config.Detect(addr)
	switch {
	case err != nil:
		return nil, &maskErr{0, err}
	case ws[0].Type == "http":
		return nil, &maskErr{0, errors.New("a web address goes under HTTP(S)")}
	case ws[0].Type == "tcp" && ports != "":
		return nil, &maskErr{at, errors.New("the address has ports already: give them once, here or after the address")}
	case ws[0].Type == "tcp":
		ws, err = checkPorts(ws)
		return ws, wrapAt(0, err)
	case ports == "":
		return nil, &maskErr{at, errors.New("type a port from 1 to 65535, several with commas: 22,80,443")}
	}
	ps, err := config.ParsePorts(ports)
	if err != nil {
		return nil, &maskErr{at, err}
	}
	if len(ps) > maxPorts {
		return nil, &maskErr{at, fmt.Errorf("at most %d ports at once", maxPorts)}
	}
	ws, err = config.TCPWatches(ws[0].Target, ps)
	return ws, wrapAt(at, err)
}

func checkPorts(ws []config.Watch) ([]config.Watch, error) {
	if len(ws) > maxPorts {
		return nil, fmt.Errorf("at most %d ports at once", maxPorts)
	}
	return ws, nil
}

func wrapAt(i int, err error) error {
	if err == nil {
		return nil
	}
	return &maskErr{i, err}
}

// hostWatches reads the Host mask: Up check (ping, a port, none) and the TCP ports.
func hostWatches(f *form, v func(int) string) ([]config.Watch, error) {
	h, err := bareHost(v(0), "ports go in the TCP ports field")
	if err != nil {
		return nil, &maskErr{0, err}
	}
	var ws []config.Watch
	switch f.vals[2] {
	case aliveOpts[0]:
		w, err := config.PingWatch(h)
		if err != nil {
			return nil, &maskErr{0, err}
		}
		ws = append(ws, w)
	case aliveOpts[1]:
		ps, err := config.ParsePorts(v(3))
		if err == nil && len(ps) != 1 {
			err = errors.New("one port")
		}
		if err != nil {
			return nil, &maskErr{3, err}
		}
		w, err := config.HostWatch(h, ps[0])
		if err != nil {
			return nil, &maskErr{0, err}
		}
		w.Name = h
		ws = append(ws, w)
	}
	if v(4) != "" {
		ps, err := config.ParsePorts(v(4))
		if err != nil {
			return nil, &maskErr{4, err}
		}
		if len(ps) > maxPorts {
			return nil, &maskErr{4, fmt.Errorf("at most %d ports at once", maxPorts)}
		}
		tw, err := config.TCPWatches(h, ps)
		if err != nil {
			return nil, &maskErr{4, err}
		}
		ws = append(ws, tw...)
	}
	if len(ws) == 0 {
		return nil, &maskErr{2, errors.New("set Up check to Ping or TCP port, or type TCP ports")}
	}
	return ws, nil
}

// planOf names the checks, finds their config keys and builds them, in a copy of the file.
// Several ports (or ports next to a ping) with a name of your own: NAS 22, NAS 80.
func (m *model) planOf(f *form, ws []config.Watch, name string) (*plan, error) {
	tmp := m.file.Clone()
	var old string
	if e := f.mk.edit; e != nil {
		old = e.key
		if len(ws) != 1 {
			return nil, errors.New("one check")
		}
	}
	nTCP := 0
	for _, w := range ws {
		if w.Type == "tcp" {
			nTCP++
		}
	}
	pl := &plan{tmp: tmp}
	scratch := tmp.Clone()
	if old != "" {
		scratch.Remove(old) // its own name is free again
	}
	for _, w := range ws {
		n := name
		switch {
		case n == "":
			n = w.Name
		case w.Type == "tcp" && (nTCP > 1 || len(ws) > nTCP):
			n += " " + w.Target[strings.LastIndex(w.Target, ":")+1:]
		}
		key := config.FreeKey(scratch, w.Type, n)
		if old != "" && n == f.mk.edit.spec.Shown() {
			key = old // same name: same check, the history stays
		}
		scratch.Set(key, w.Value(n))
		if old != "" {
			tmp.Replace(old, key, w.Value(n))
		} else {
			tmp.Set(key, w.Value(n))
		}
		pl.items = append(pl.items, planItem{w: w, name: n, key: key})
	}
	cfg, err := config.Parse(strings.NewReader(tmp.Text()))
	if err != nil {
		return nil, err
	}
	pl.timeout = cfg.Timeout
	built := map[string]checks.Check{}
	for _, x := range checks.Build(cfg, func(string, ...any) {}) {
		built[x.ID()] = x
	}
	for i, it := range pl.items {
		pl.items[i].c = built[it.w.Type+":"+strings.ToLower(strings.TrimPrefix(it.key, strings.ToUpper(it.w.Type)+"_"))]
		if pl.items[i].c == nil {
			return nil, errors.New("no check built for " + it.key)
		}
	}
	return pl, nil
}

// maskProbe plans the checks and runs each once, without saving. Esc while it runs
// goes back to the fields.
func (m *model) maskProbe(f *form) string {
	pl, err := m.maskPlan(f)
	if err != nil {
		var me *maskErr
		if errors.As(err, &me) {
			f.idx = me.at // the cursor goes to the field that is wrong
		}
		return err.Error()
	}
	ctx, cancel := context.WithTimeout(m.ctx, pl.timeout+time.Second)
	f.mk.pl, f.busy, f.err = pl, cancel, ""
	f.res = "Checking ..."
	f.setPhase(phBusy)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				m.post(func(*model) { panic(r) }) // re-panic on the UI goroutine so the terminal is restored
			}
		}()
		rs := make([]checks.Result, len(pl.items))
		var wg sync.WaitGroup
		for i, it := range pl.items {
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() {
					if r := recover(); r != nil {
						m.post(func(*model) { panic(r) })
					}
				}()
				rs[i] = it.c.Run(ctx)
			}()
		}
		wg.Wait()
		m.post(func(m *model) {
			cancel()
			if m.dk != dForm || m.form != f || f.phase != phBusy || f.mk.pl != pl {
				return // Esc: back in the fields (or a newer probe runs), nothing to show
			}
			f.busy = nil
			m.maskResult(f, rs)
		})
	}()
	return ""
}

// maskResult turns the probe's results into lines and moves to the result phase.
func (m *model) maskResult(f *form, rs []checks.Result) {
	k, pl := f.mk, f.mk.pl
	k.lines, k.bad, k.note, k.sugg, k.dup = nil, nil, "", "", false
	noPing := false
	for i, it := range pl.items {
		r := rs[i]
		if r.Status == checks.OK {
			v := r.Value
			if it.w.Contains != "" { // the check passed, so the text is on the page: say so
				v += fmt.Sprintf(", page contains %q", it.w.Contains)
			}
			k.lines = append(k.lines, m.th.g.good+" "+it.name+": "+v)
			k.bad = append(k.bad, false)
			continue
		}
		k.lines = append(k.lines, m.th.g.bad+" "+it.name+": "+cmp.Or(r.Detail, r.Value, "no result"))
		k.bad = append(k.bad, true)
		noPing = noPing || it.w.Type == "ping" && r.NoAnswer
	}
	if d := m.doubles(pl, k.edit); d != "" { // what Save would duplicate comes first
		k.dup = true
		k.note = d
	}
	if e := k.edit; e != nil && pl.items[0].key != e.key {
		k.note = join(k.note, "New name, so a new check: the history of "+e.spec.Shown()+" is removed.")
	} else if e != nil {
		// the name stayed, the target did not: a name that spells the old port or host is now wrong
		if to := renameTo(e.spec.Shown(), e.spec.Target, pl.items[0].w.Target); to != "" {
			k.sugg = to
			k.note = join(k.note, fmt.Sprintf("The name %q is out of date, the check now watches %s. Save keeps the name. Rename and save uses %q as a new check; the history of %s is removed.",
				e.spec.Shown(), config.ShortTarget(pl.items[0].w.Target), to, e.spec.Shown()))
		}
	}
	if noPing {
		k.note = join(k.note, "No answer to ping. Some machines (Windows) block it: go Back and use a TCP port.")
	}
	f.setPhase(phResult)
}

// maskAct runs a button: Check and Cancel while typing; Save, Back and Discard after the probe.
func (m *model) maskAct(f *form, i int) string {
	switch f.btns[i] {
	case "Check":
		return m.maskProbe(f)
	case "Back":
		f.setPhase(phInput)
	case "Save", "Save anyway":
		m.maskSave(f)
	case "Rename and save":
		return m.renameSave(f)
	default: // Cancel, Discard: nothing was written
		m.leave(f)
	}
	return ""
}

// maskSave writes the probed checks (the only write of the whole flow).
func (m *model) maskSave(f *form) {
	pl := f.mk.pl
	m.lines = nil
	var names []string
	for _, it := range pl.items {
		names = append(names, it.name)
	}
	verb := "Added "
	if f.mk.edit != nil {
		verb = "Changed "
	}
	saved := m.commit(pl.tmp, verb+strings.Join(names, ", ")+".")
	m.afterAdd(saved && f.mk.edit == nil)
}

// renameSave saves the probed checks under the offered name: a new check, as the note said.
func (m *model) renameSave(f *form) string {
	k := f.mk
	ws := make([]config.Watch, len(k.pl.items))
	for i, it := range k.pl.items {
		ws[i] = it.w
	}
	pl, err := m.planOf(f, ws, k.sugg)
	if err != nil {
		return err.Error()
	}
	k.pl = pl
	m.maskSave(f)
	return ""
}

// doubles says which of the planned checks the config has already: same type, same target.
// An edit does not count the check it replaces.
func (m *model) doubles(pl *plan, edit *editTarget) string {
	if m.snap.cfg == nil {
		return ""
	}
	var out []string
	for _, it := range pl.items {
		for _, s := range m.snap.cfg.Checks {
			if (edit != nil && keyOf(s) == edit.key) || s.Type != it.w.Type || !sameTarget(s.Type, s.Target, it.w.Target) {
				continue
			}
			out = append(out, fmt.Sprintf("%s is already watched as %q.", config.ShortTarget(it.w.Target), s.Shown()))
			break
		}
	}
	if len(out) == 0 {
		return ""
	}
	return strings.Join(out, " ") + " Save adds another."
}

// sameTarget: two targets of one type name the same thing (host names and a trailing "/" do not count).
func sameTarget(typ, a, b string) bool {
	if typ != "http" {
		return strings.EqualFold(a, b)
	}
	ua, ea := url.Parse(a)
	ub, eb := url.Parse(b)
	if ea != nil || eb != nil {
		return a == b
	}
	return strings.EqualFold(ua.Scheme+"://"+ua.Host, ub.Scheme+"://"+ub.Host) &&
		strings.TrimSuffix(ua.EscapedPath(), "/") == strings.TrimSuffix(ub.EscapedPath(), "/") && ua.RawQuery == ub.RawQuery
}

// splitTarget is the host and the port of a target (URL, host:port or a bare host).
func splitTarget(t string) (host, port string) {
	if u, err := url.Parse(t); err == nil && u.Host != "" {
		return u.Hostname(), u.Port()
	}
	if h, p, err := net.SplitHostPort(t); err == nil {
		return h, p
	}
	return t, ""
}

// renameTo is name with the old port or host of oldT swapped for those of newT, "" if name
// does not spell either (then it was not made from the target) or the target is the same.
func renameTo(name, oldT, newT string) string {
	oh, op := splitTarget(oldT)
	nh, np := splitTarget(newT)
	out := name
	swap := func(from, to string) {
		if from == "" || to == "" || from == to {
			return
		}
		re := regexp.MustCompile(`(^|[^0-9A-Za-z.])` + regexp.QuoteMeta(from) + `($|[^0-9A-Za-z.])`)
		out = re.ReplaceAllString(out, "${1}"+to+"${2}")
	}
	swap(op, np)
	swap(oh, nh)
	if out == name {
		return ""
	}
	return out
}

// maskKey handles keys while the probe runs or its result waits.
func (m *model) maskKey(f *form, k Key) {
	if f.phase == phBusy {
		if k.Code == Esc {
			f.busy()
			f.busy = nil
			f.setPhase(phInput)
		}
		return
	}
	base, n := f.nf(), len(f.btns)
	switch {
	case k.Code == Esc:
		f.setPhase(phInput)
	case k.Code == Left || k.Code == Up || k.Code == BackTab:
		f.idx = base + (f.idx-base+n-1)%n
	case k.Code == Right || k.Code == Down || k.Code == Tab:
		f.idx = base + (f.idx-base+1)%n
	case k.Code == Enter:
		f.err = m.maskAct(f, f.idx-base)
	}
}

func (m *model) drawPick(fr *frame) (string, []kv) {
	w := fr.cw()
	rows := []drow{line("What do you want to watch?", sDbold), line("", sDlg)}
	for i, it := range m.picks() {
		st, mk := sDlg, fr.th.g.radOff
		if i == m.pick {
			st, mk = sBtnOn, fr.th.g.radOn
		}
		rows = append(rows, drow{segs: []seg{{mk + " " + it.name, st}}})
		for _, l := range wrap(it.about, w-4) {
			rows = append(rows, drow{segs: []seg{{"    " + l, sDdim}}})
		}
	}
	fr.lines(rows)
	return "Nothing is saved before you have seen the result of a check.", []kv{{fr.th.g.updown, "move"}, {"Enter", "choose"}, {"Esc", "back"}}
}

// drawMaskRun draws the probe and its result in place of the fields.
func (m *model) drawMaskRun(fr *frame, f *form) (string, []kv) {
	w := fr.cw()
	k := f.mk
	if f.phase == phBusy {
		fr.lines([]drow{line(f.res, sDlg)})
		return "Checking ... Esc goes back, nothing is saved.", []kv{{"Esc", "back"}}
	}
	failed := k.failed()
	verb := "adds"
	if k.edit != nil {
		verb = "changes"
	}
	var sum string
	switch {
	case failed == 0 && len(k.lines) == 1:
		sum = "The check works. Save " + verb + " it."
	case failed == 0:
		sum = fmt.Sprintf("All %d checks work. Save %s them.", len(k.lines), verb)
	default:
		sum = fmt.Sprintf("%d of %d failed. Go Back to correct it, or Save anyway if the service is just down now.", failed, len(k.lines))
	}
	tail := wrapRows(sum, w, sDbold)
	for _, n := range strings.Split(k.note, "\n") { // one paragraph per note
		if n != "" {
			tail = append(tail, line("", sDlg))
			tail = append(tail, wrapRows(n, w, sDlg)...)
		}
	}
	btns := fr.buttons(f.btns, f.idx-f.nf(), w)
	budget := max(fr.ih-len(tail)-len(btns)-2, 3) // two blank lines
	order := make([]int, len(k.lines))
	for i := range order {
		order[i] = i
	}
	if len(order) > budget { // too many to show: the failed ones first
		slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(btoi(!k.bad[a]), btoi(!k.bad[b])) })
		order = order[:budget-1]
		slices.Sort(order)
	}
	var rows []drow
	for _, i := range order {
		rows = append(rows, wrapRows(k.lines[i], w, sDlg)...)
	}
	if len(order) < len(k.lines) {
		rows = append(rows, line("... and "+strconv.Itoa(len(k.lines)-len(order))+" more", sDdim))
	}
	rows = append(rows, line("", sDlg))
	rows = append(rows, tail...)
	rows = append(rows, line("", sDlg))
	rows = append(rows, btns...)
	fr.lines(rows)
	return "Nothing is saved yet.", []kv{{"Tab", "next button"}, {"Enter", "choose"}, {"Esc", "back"}}
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// join puts a note after the ones before it, one paragraph each.
func join(a, b string) string { return strings.TrimSpace(a + "\n" + b) }
