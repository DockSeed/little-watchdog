// SPDX-FileCopyrightText: the little-watchdog contributors
// SPDX-License-Identifier: MIT

package state

import (
	"fmt"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/DockSeed/little-watchdog/internal/checks"
	"github.com/DockSeed/little-watchdog/internal/telegram"
)

// When is t as the clock time of today, with the date when it was another day.
func When(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	if y1, m1, d1 := t.Date(); y1 == now.Year() && m1 == now.Month() && d1 == now.Day() {
		return t.Format("15:04")
	}
	if t.Year() != now.Year() {
		return t.Format("Jan 2 2006 15:04")
	}
	return t.Format("Jan 2 15:04")
}

func dur(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d s", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	}
	return fmt.Sprintf("%d h %d min", int(d.Hours()), int(d.Minutes())%60)
}

// ShownSince is when the shown state began: the first failed check of a
// failing streak, else the last change. An older OK counts from the daemon
// start (clamped), since nothing was checked while the daemon was down.
func ShownSince(e Entry, started time.Time) (t time.Time, clamped bool) {
	if !e.DownSince.IsZero() {
		return e.DownSince, false
	}
	if !started.IsZero() && !e.Since.IsZero() && e.Since.Before(started) {
		return started, true
	}
	return e.Since, false
}

// Recovering is the hint for a reported FAIL that has good results again but not yet
// recoverAfter of them in a row: "answers again" (a machine check: "ok again") and
// "all-clear after 1 more good try". Both are empty otherwise.
func Recovering(en Entry, recoverAfter int) (again, progress string) {
	if en.Reported != checks.FAIL || en.OKs <= 0 || recoverAfter <= 0 {
		return "", ""
	}
	again = "ok again"
	if isService(en.Type) {
		again = "answers again"
	}
	if en.OKs >= recoverAfter { // RECOVER_AFTER was lowered by a reload
		return again, "all-clear on the next good try"
	}
	if n := recoverAfter - en.OKs; n > 1 {
		return again, fmt.Sprintf("all-clear after %d more good tries", n)
	}
	return again, "all-clear after 1 more good try"
}

// Table renders entries as an aligned text table; started is the daemon start,
// recoverAfter the RECOVER_AFTER for the recovery hint (0 = no hint).
func Table(es []Entry, recoverAfter int, started, now time.Time) string {
	var sb strings.Builder
	tw := tabwriter.NewWriter(&sb, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tTYPE\tSTATE\tSINCE\tVALUE")
	for _, en := range es {
		since := "-"
		if t, _ := ShownSince(en, started); !t.IsZero() {
			since = When(t, now)
		}
		val := checks.Sanitize(en.Value)
		if en.NoValue && en.Reported != checks.UNKNOWN {
			val += " (no verdict yet)"
		} else if again, n := Recovering(en, recoverAfter); again != "" {
			val += " (" + again + ", " + n + ")"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", checks.Sanitize(en.Name), checks.Clean(en.Type), checks.Clean(string(en.Reported)), since, val)
	}
	tw.Flush()
	return sb.String()
}

// Section lists for /status and the TUI: this machine first, then the services.
var (
	MachineTypes = []string{"cpu", "mem", "disk", "temp"}
	ServiceTypes = []string{"http", "tcp", "host", "ping"}
)

// Headings of the two groups, in /status and in the TUI.
const (
	MachineHead = "This machine"
	ServiceHead = "Services"
)

// Rank is the position of t in list; len(list) if it is not there.
func Rank(list []string, t string) int {
	for i, x := range list {
		if x == t {
			return i
		}
	}
	return len(list)
}

// Brief renders entries for the Telegram /status reply (Telegram HTML): a bold summary line, then the
// machine's own checks and the services under a heading each. started is the daemon start,
// recoverAfter the RECOVER_AFTER for the recovery hint (0 = no hint).
func Brief(host string, es []Entry, recoverAfter int, started, now time.Time) string {
	if len(es) == 0 {
		return telegram.Head(host, "no checks are set up.")
	}
	var sb strings.Builder
	failing := 0
	for _, en := range es {
		if en.Reported == checks.FAIL {
			failing++
		}
	}
	switch {
	case failing == 0:
		sb.WriteString(telegram.Head(host, checks.Count(len(es))+", none failing.") + "\n")
	default:
		sb.WriteString(telegram.Head(host, fmt.Sprintf("%d of %s failing.", failing, checks.Count(len(es)))) + "\n")
	}
	var mach, svc []Entry
	for _, en := range es {
		if Rank(MachineTypes, en.Type) < len(MachineTypes) {
			mach = append(mach, en)
		} else {
			svc = append(svc, en)
		}
	}
	sort.SliceStable(mach, func(i, j int) bool { return Rank(MachineTypes, mach[i].Type) < Rank(MachineTypes, mach[j].Type) })
	sort.SliceStable(svc, func(i, j int) bool { return Rank(ServiceTypes, svc[i].Type) < Rank(ServiceTypes, svc[j].Type) })
	for _, g := range []struct {
		head string
		es   []Entry
	}{{MachineHead, mach}, {ServiceHead, svc}} {
		if len(g.es) == 0 {
			continue
		}
		sb.WriteString("<b>" + g.head + "</b>\n")
		for _, en := range g.es {
			sb.WriteString(briefLine(en, recoverAfter, started, now) + "\n")
		}
	}
	return strings.TrimRight(sb.String(), "\n")
}

// briefLine is "MARK name: value" (Telegram HTML) with the state added only where it is not plain ok.
func briefLine(en Entry, recoverAfter int, started, now time.Time) string {
	name, val := telegram.B(checks.Sanitize(en.Name)), telegram.Esc(checks.Sanitize(en.Value))
	with := func(state string) string { // value first; its own brackets stay single
		if val == "" {
			return state
		}
		return val + ", " + state
	}
	switch en.Reported {
	case checks.FAIL:
		state := "failing"
		if !en.DownSince.IsZero() {
			state = "down since " + When(en.DownSince, now)
		}
		if en.NoValue && val != "" { // no verdict: state first
			return "❌ " + name + ": " + state + ", " + val
		}
		if again, n := Recovering(en, recoverAfter); again != "" { // short: no good value
			return "❌ " + name + ": " + again + ", " + n + ". " + strings.ToUpper(state[:1]) + state[1:] + "."
		}
		return "❌ " + name + ": " + with(state)
	case checks.UNKNOWN:
		return "- " + name + ": " + with("not known yet")
	}
	if en.NoValue { // the ok is from an earlier result
		s := "✅ " + name + ": ok so far"
		switch v := en.VerdictAt; {
		case !started.IsZero() && v.Before(started) && en.Since.Before(started):
			s = "✅ " + name + ": ok before the restart at " + When(started, now)
		case !v.IsZero():
			s = "✅ " + name + ": ok at " + When(v, now)
		}
		if val != "" {
			s += ", " + val
		}
		return s
	}
	if val == "" {
		val = "ok"
	}
	return "✅ " + name + ": " + val
}
