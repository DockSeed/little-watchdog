// SPDX-FileCopyrightText: the little-watchdog contributors
// SPDX-License-Identifier: MIT

package app

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DockSeed/little-watchdog/internal/config"
	"github.com/DockSeed/little-watchdog/internal/state"
	"github.com/DockSeed/little-watchdog/internal/telegram"
	"github.com/DockSeed/little-watchdog/internal/testfake"
)

func TestStatusAnsweredOncePer10s(t *testing.T) {
	f, srv := testfake.Start(tok)
	defer srv.Close()
	var buf bytes.Buffer
	a, _ := newApp(t, srv.URL, "", &buf)
	ctx, cancel := context.WithCancel(context.Background())
	a.Cycle(ctx)
	done := make(chan struct{})
	go func() { a.Poll(ctx); close(done) }()
	time.Sleep(300 * time.Millisecond)
	for i := 0; i < 4; i++ {
		f.AddMessage(42, "/status")
	}
	time.Sleep(800 * time.Millisecond)
	cancel()
	<-done
	if got := f.Texts(); len(got) != 1 {
		t.Fatalf("%d replies: %q", len(got), got)
	}
}

func TestPollStepsAsideWhilePairing(t *testing.T) {
	f, srv := testfake.Start(tok)
	defer srv.Close()
	var buf bytes.Buffer
	a, _ := newApp(t, srv.URL, "", &buf)
	a.Path = filepath.Join(t.TempDir(), "c.env")
	release, err := config.MarkPairing(a.Path)
	if err != nil {
		t.Fatal(err)
	}
	a.Now = time.Now
	ctx, cancel := context.WithCancel(context.Background())
	fk.OnWait = func(time.Duration) {
		if len(fk.Sleeps()) >= 3 {
			cancel()
		}
	}
	a.Poll(ctx)
	f.Set(func(f *testfake.Telegram) {
		if len(f.PollTimeouts) != 0 {
			t.Errorf("polled %v while the setup runs", f.PollTimeouts)
		}
	})
	release()
	if config.PairingActive(a.Path, time.Now()) {
		t.Fatal("marker stays")
	}
}

func TestStatusForAnotherBotIsNotAnswered(t *testing.T) {
	f, srv := testfake.Start(tok)
	defer srv.Close()
	var buf bytes.Buffer
	a, _ := newApp(t, srv.URL, "", &buf)
	ctx, cancel := context.WithCancel(context.Background())
	a.Cycle(ctx)
	done := make(chan struct{})
	go func() { a.Poll(ctx); close(done) }()
	time.Sleep(300 * time.Millisecond)
	f.AddMessage(42, "/status@some_other_bot")
	time.Sleep(600 * time.Millisecond)
	if got := f.Texts(); len(got) != 0 {
		t.Fatalf("answered a command meant for another bot: %q", got)
	}
	f.AddMessage(42, "/status@FakeBot") // our own name, any case
	waitFor(t, func() bool { return len(f.Texts()) == 1 })
	cancel()
	<-done
}

func TestLongStatusIsSentInParts(t *testing.T) {
	f, srv := testfake.Start(tok)
	defer srv.Close()
	var buf bytes.Buffer
	a, _ := newApp(t, srv.URL, "", &buf)
	for i := 0; i < 300; i++ {
		addCheck(a, fmt.Sprintf("web-service-with-a-fairly-long-name-%03d", i))
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.Cycle(ctx)
	done := make(chan struct{})
	go func() { a.Poll(ctx); close(done) }()
	// updates older than the first lookup are skipped: send /status once the poll loop runs
	waitFor(t, func() bool {
		n := 0
		f.Set(func(f *testfake.Telegram) { n = f.Calls["getUpdates"] })
		return n >= 2
	})
	f.AddMessage(42, "/status")
	waitFor(t, func() bool { return strings.Contains(strings.Join(f.Texts(), "\n"), "-299") })
	cancel()
	<-done
	got := f.Texts()
	if len(got) < 2 {
		t.Fatalf("%d parts", len(got))
	}
	all := strings.Join(got, "\n")
	validAll(t, f, got)
	if !strings.HasPrefix(got[0], "<b>testhost: 301 checks, none failing.</b>\n<b>Services</b>\n✅ <b>http:web</b>: ok\n✅ <b>web-service") {
		t.Errorf("first part %.120q", got[0])
	}
	for i, p := range got {
		if telegram.Len16(p) > telegram.MaxText {
			t.Errorf("part %d is %d units", i, telegram.Len16(p))
		}
	}
	for _, n := range []string{"-000", "-150", "-299"} {
		if !strings.Contains(all, n) {
			t.Errorf("%s missing from /status", n)
		}
	}
}

// The getUpdates offset lives in memory only. A daemon without a state file
// (lost, deleted, or kept in RAM) must not answer commands from before its start.
func TestPollIgnoresCommandsFromBeforeStart(t *testing.T) {
	f, srv := testfake.Start(tok)
	defer srv.Close()
	for i := 0; i < 3; i++ {
		f.AddMessage(42, "/status") // sent while the daemon was down
	}
	var buf bytes.Buffer
	a, _ := newApp(t, srv.URL, "", &buf) // fresh state, no file
	ctx, cancel := context.WithCancel(context.Background())
	a.Cycle(ctx)
	done := make(chan struct{})
	go func() { a.Poll(ctx); close(done) }()
	time.Sleep(700 * time.Millisecond)
	if got := f.Texts(); len(got) != 0 {
		t.Fatalf("answered old commands: %q", got)
	}
	f.AddMessage(42, "/status") // a new one is answered
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && len(f.Texts()) == 0 {
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
	if got := f.Texts(); len(got) != 1 {
		t.Fatalf("%q", got)
	}
}

func TestConflictKind(t *testing.T) {
	for desc, want := range map[string]string{
		"Conflict: can't use getUpdates method while webhook is active; use deleteWebhook to delete the webhook first": state.ConflictWebhook,
		"Conflict: terminated by other getUpdates request; make sure that only one bot instance is running":            state.ConflictPoller,
		"Conflict": state.ConflictUnknown,
	} {
		if got := conflictKind(desc); got != want {
			t.Errorf("%q: %s, want %s", desc, got, want)
		}
	}
}

func pollUntilRetries(t *testing.T, a *App, f *testfake.Telegram, n int) {
	t.Helper()
	pollUntil(t, a, func() bool {
		var c int
		f.Set(func(f *testfake.Telegram) { c = f.Calls["getUpdates"] })
		return c >= n
	})
}

// pollUntil runs Poll until cond holds (generous deadline), then stops it.
func pollUntil(t *testing.T, a *App, cond func() bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { a.Poll(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	waitFor(t, cond)
}

func TestConflictIsAnnouncedOncePerStreakAndRecorded(t *testing.T) {
	for _, tc := range []struct{ desc, kind, text string }{
		{"", state.ConflictPoller, "this bot is also used elsewhere, so /status does not work here. Use one bot per machine."},
		{"Conflict: can't use getUpdates method while webhook is active", state.ConflictWebhook, "a webhook is set for this bot"},
	} {
		f, srv := testfake.Start(tok)
		f.Set(func(f *testfake.Telegram) { f.Fail409, f.Desc409 = true, tc.desc })
		var buf bytes.Buffer
		a, _ := newApp(t, srv.URL, "", &buf)
		pollUntilRetries(t, a, f, 5)
		a.Deliver(context.Background())
		got := f.Texts()
		if len(got) != 1 || !strings.Contains(got[0], tc.text) || !strings.HasPrefix(got[0], "<b>testhost</b>: ") {
			t.Fatalf("%s: one notice per streak expected: %q", tc.kind, got)
		}
		if a.Eng.Conflict() != tc.kind {
			t.Fatalf("meta %q, want %q", a.Eng.Conflict(), tc.kind)
		}
		// more retries of the same streak say nothing; a fixed bot clears the record
		pollUntilRetries(t, a, f, 12)
		a.Deliver(context.Background())
		if n := len(f.Texts()); n != 1 {
			t.Fatalf("%d notices", n)
		}
		f.Set(func(f *testfake.Telegram) { f.Fail409 = false })
		// the call count says nothing about a successful answer being processed
		// (the count includes the in-flight call): wait for the record itself
		pollUntil(t, a, func() bool { return a.Eng.Conflict() == "" })
		srv.Close()
	}
}

func TestRestartDuringConflictDoesNotAnnounceAgain(t *testing.T) {
	f, srv := testfake.Start(tok)
	defer srv.Close()
	f.Set(func(f *testfake.Telegram) { f.Fail409 = true })
	var buf bytes.Buffer
	a, _ := newApp(t, srv.URL, "", &buf)
	pollUntilRetries(t, a, f, 3)
	a.saveState(true)
	b, _ := newApp(t, srv.URL, "", &buf)
	b.Cfg.StateFile = a.Cfg.StateFile
	b.LoadState()
	pollUntilRetries(t, b, f, 8)
	b.Deliver(context.Background())
	a.Deliver(context.Background())
	if n := len(f.Texts()); n != 1 {
		t.Fatalf("%d notices: %q", n, f.Texts())
	}
}
