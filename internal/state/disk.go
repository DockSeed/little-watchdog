// SPDX-FileCopyrightText: the little-watchdog contributors
// SPDX-License-Identifier: MIT

package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/DockSeed/little-watchdog/internal/checks"
	"github.com/DockSeed/little-watchdog/internal/telegram"
)

// fileVersion is the state file format. 2: Pending and LastMsg hold Telegram HTML;
// 1 (and files without a version) held plain text, which Load converts once.
const fileVersion = 2

type file struct {
	Version  int               `json:"version"`
	Checks   map[string]*Entry `json:"checks"`
	Telegram *Telegram         `json:"telegram,omitempty"`
	Deadman  *Deadman          `json:"deadman,omitempty"`
	Updates  *Updates          `json:"updates,omitempty"`
	Foot     *Footprint        `json:"footprint,omitempty"`
	Hist     *History          `json:"history,omitempty"` // 24 h in 10 minute buckets (additive: 0.4.0 ignores it)
}

// Load reads the state file and keeps only ids in valid. A missing file is
// normal; a broken one yields a warning and an empty state.
func (e *Engine) Load(path string, valid map[string]bool) (warn string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.entries = map[string]*Entry{}
	e.hist = newHist()
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return ""
		}
		return fmt.Sprintf("state file unreadable (%v), starting empty", err)
	}
	var f file
	if err := json.Unmarshal(b, &f); err != nil {
		return fmt.Sprintf("state file corrupt (%v), starting empty", err)
	}
	for id, en := range f.Checks {
		if en != nil && valid[id] {
			if f.Version < fileVersion {
				en.LastMsg = telegram.Esc(en.LastMsg)
				for i, m := range en.Pending {
					en.Pending[i] = telegram.Esc(m)
				}
			}
			e.entries[id] = en
		}
	}
	e.hist = decode(f.Hist, valid) // a history it cannot read is left out, never an error
	if f.Telegram != nil {
		e.tg = *f.Telegram
	}
	if f.Deadman != nil {
		e.dm = *f.Deadman
	}
	if f.Updates != nil {
		e.up = *f.Updates
	}
	return ""
}

// refreshEvery bounds how stale Value/LastRun may get on disk.
const refreshEvery = 10 * time.Minute

// counterEvery is the shortest gap between two writes caused only by streak counters
// (a flapping check); changes of the reported state and messages are written at once.
const counterEvery = 5 * time.Minute

// warmEvery is the shortest gap between two writes caused only by warm-up values (the CPU
// window filling after a start or reload): the screen shows them, the 10 min refresh is too late.
// Below a minute, so a 1 min round whose results come a little early still writes each round.
const warmEvery = 50 * time.Second

// SaveIfDue writes only when something that matters changed or the file is older than refreshEvery.
func (e *Engine) SaveIfDue(path string, now time.Time) error {
	e.mu.Lock()
	due := e.dirty || e.savedAt.IsZero() || now.Sub(e.savedAt) >= refreshEvery || (e.cdirty && now.Sub(e.cAt) >= counterEvery) ||
		(e.wdirty && now.Sub(e.savedAt) >= warmEvery)
	e.mu.Unlock()
	if !due {
		return nil
	}
	return e.save(path, now)
}

// Save always writes the state atomically.
func (e *Engine) Save(path string) error { return e.save(path, time.Now()) }

// save writes temp file, fsync, rename, mode 0640 (the group may read; no secrets in it).
func (e *Engine) save(path string, now time.Time) (rerr error) {
	e.saveMu.Lock()
	defer e.saveMu.Unlock()
	e.mu.Lock()
	tg, dm := e.tg, e.dm
	f := file{Version: fileVersion, Checks: e.entries, Telegram: &tg}
	if dm.URLFP != "" {
		f.Deadman = &dm
	}
	if e.up != (Updates{}) {
		up := e.up
		f.Updates = &up
	}
	f.Foot = e.footprint(now)
	f.Hist = e.hist.encode()
	fb := e.fine.encode(now)
	b, err := json.Marshal(f)
	if e.cdirty {
		e.cAt = now
	}
	e.dirty, e.cdirty, e.wdirty = false, false, false
	e.mu.Unlock()
	defer func() { // any failure keeps the state dirty, so the next cycle writes again
		if rerr != nil {
			e.mu.Lock()
			e.dirty = true
			e.mu.Unlock()
		}
	}()
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	// kept: STATE_FILE may name a directory that does not exist yet (existing configs); the temp
	// file plus rename below replaces a link at the final name instead of following it.
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	if err := atomicWrite(path, b, ".state-*.tmp", true); err != nil {
		return err
	}
	e.writeFine(path, fb)
	e.mu.Lock()
	e.savedAt, e.writes = now, e.writes+1
	e.mu.Unlock()
	if d, err := os.Open(dir); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}

// writeFine puts the fine history in RAM (FinePath), without fsync: it means nothing after a
// reboot and may be torn (ParseFine copes). Without a usable FinePath it goes next to the state
// file. A failure costs the history only, never the state.
func (e *Engine) writeFine(path string, fb []byte) {
	if e.FinePath != "" && atomicWrite(e.FinePath, fb, ".fine-*.tmp", false) == nil {
		return
	}
	atomicWrite(path+FineSuffix, fb, ".fine-*.tmp", false)
}

// Writable reports why the directory of path cannot take a new file; it leaves nothing behind.
func Writable(path string) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".probe-*.tmp")
	if err != nil {
		return err
	}
	f.Close()
	return os.Remove(f.Name())
}

// ReadFile loads a state file for the status command (no filtering).
func ReadFile(path string) ([]Entry, error) {
	st, err := ReadAll(path)
	return st.Entries, err
}

// Snap is a state file as read: the checks and the Telegram and dead-man meta (nil if never written).
type Snap struct {
	Entries  []Entry
	Telegram *Telegram
	Deadman  *Deadman
	Updates  *Updates
	Foot     *Footprint
	Hist     *Hist // nil when the file has none
}

// ReadAll is ReadFile plus the meta.
func ReadAll(path string) (st Snap, err error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return st, err
	}
	var f file
	if err := json.Unmarshal(b, &f); err != nil {
		return st, fmt.Errorf("state file corrupt: %w", err)
	}
	if f.Telegram != nil {
		t := *f.Telegram
		t.Err = checks.Sanitize(t.Err)
		st.Telegram = &t
	}
	if f.Deadman != nil {
		d := *f.Deadman
		d.Err, d.URLFP = checks.Sanitize(d.Err), checks.Sanitize(d.URLFP)
		st.Deadman = &d
	}
	if f.Updates != nil {
		u := *f.Updates
		u.Conflict = checks.Clean(u.Conflict)
		st.Updates = &u
	}
	st.Foot = f.Foot
	st.Hist = f.Hist.Hist()
	out := []Entry(nil)
	for id, en := range f.Checks {
		if en != nil {
			c := *en
			c.ID = id
			c.Name, c.Value = checks.Sanitize(c.Name), checks.Sanitize(c.Value)
			c.Detail, c.LastMsg = checks.Sanitize(c.Detail), checks.Sanitize(c.LastMsg)
			c.Help = checks.Sanitize(c.Help)
			out = append(out, c)
		}
	}
	sortEntries(out)
	st.Entries = out
	return st, nil
}

// BeatSuffix names the heartbeat file next to the state file.
const BeatSuffix = ".alive"

// Beat marks the daemon alive: it only touches the mtime of <state>.alive (no data, no fsync).
// It never follows a link at that name (the directory may be group-writable): the open fails
// instead, and the time is set on the opened file, not on the path.
func Beat(statePath string, now time.Time) error {
	f, err := os.OpenFile(statePath+BeatSuffix, os.O_WRONLY|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o640)
	if err != nil {
		return err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return errors.New("heartbeat file is not a regular file")
	}
	tv := syscall.NsecToTimeval(now.UnixNano())
	return syscall.Futimes(int(f.Fd()), []syscall.Timeval{tv, tv})
}

// LastBeat returns the daemon's latest heartbeat among the given state file names (a daemon
// beats in /run, or next to its state file where that is not possible); ok is false if there
// never was one.
func LastBeat(statePaths ...string) (t time.Time, ok bool) {
	for _, p := range statePaths {
		if st, err := os.Stat(p + BeatSuffix); err == nil && st.ModTime().After(t) {
			t, ok = st.ModTime(), true
		}
	}
	return t, ok
}

// Stale reports a daemon whose last heartbeat, at statePath or at one of alt, is older than
// after (config.Config.StaleAfter: interval plus the time the slowest round may take).
func Stale(statePath string, after time.Duration, now time.Time, alt ...string) (age time.Duration, stale bool) {
	t, ok := LastBeat(append([]string{statePath}, alt...)...)
	if !ok {
		return 0, true
	}
	age = max(now.Sub(t), 0)
	return age, age > after
}

// atomicWrite writes b to path as temp file, fsync (if fsync), rename, mode 0640. The rename
// replaces a link at the final name instead of following it.
func atomicWrite(path string, b []byte, pattern string, fsync bool) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), pattern)
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name) // no-op after successful rename
	if err := tmp.Chmod(0o640); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if fsync {
		if err := tmp.Sync(); err != nil {
			tmp.Close()
			return err
		}
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}
