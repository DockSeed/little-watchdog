// SPDX-FileCopyrightText: the little-watchdog contributors
// SPDX-License-Identifier: MIT

package tui

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestWelcomeOnFirstStartOnly(t *testing.T) {
	r := start(t, &App{Path: etcPath(t), Size: sized})
	r.wait("Welcome to")
	f := r.frame()
	rs := check80(t, f)
	has(t, f, "Little Watchdog", "Press Enter to add your first check.", "Enter add a check", "Esc skip", "little-wd  › Welcome", "⣀")
	has(t, rs[0], "little-wd")
	lacks(t, f, "Bot token", "Address")
	r.send("\x03")
	r.finish()
	for _, body := range map[string]string{"checks": "PING_A=192.0.2.1\n", "empty file": "\n"} {
		r := start(t, &App{Path: newCfg(t, body), Size: sized})
		r.wait("Last result")
		lacks(t, r.frame(), "Welcome to", "⣀")
		r.send("\x03")
		r.finish()
	}
}

func TestWelcomeLeadsToAddCheck(t *testing.T) { // Enter: add the first check, then the notifications question once; Esc: the list, nothing is asked
	p := etcPath(t)
	r := start(t, &App{Path: p, Size: sized})
	r.wait("Welcome to")
	r.send("\x1b")
	r.wait("Last result")
	lacks(t, r.frame(), "Welcome to", "Bot token")
	r.send("\x03")
	r.finish()
	r = start(t, &App{Path: p, Size: sized})
	r.wait("Welcome to")
	r.send("\r")
	r.wait("What do you want to watch?")
	lacks(t, r.frame(), "Welcome to", "Bot token")
	r.send("j\r")
	r.wait("Ports")
	addr, _ := listener(t)
	r.send(addr + "\r\r\r")
	r.wait("Save adds it.")
	r.send("\r")
	r.wait("Saved.")
	if got := read(t, p); !strings.Contains(got, "TCP_") {
		t.Fatalf("nothing saved:\n%s", got)
	}
	// the save message stands alone: the Enter that acknowledges it decides nothing
	lacks(t, r.frame(), "Set up Telegram", "show here only")
	r.send("\r")
	// the one question, a screen of its own: equal choices, the cursor on "show here only"
	r.wait("Set up Telegram")
	lacks(t, r.frame(), "Saved.")
	check80(t, r.frame())
	has(t, flat(r.frame()), "Status › Notifications", "(•) No, show here only", "Telegram can be added later: m, Telegram.",
		"A message on your phone when a check fails, sent through the Telegram app (free).",
		"Nothing is sent. A failed check shows as FAIL in this list, and the service writes it to its log: journalctl -u little-watchdog",
		"Optional. Both ways work; nothing is asked again.")
	has(t, r.frame(), "\r\n     journalctl -u little-watchdog ") // the command on its own line, not broken
	r.send("\r")
	r.wait("Last result")
	lacks(t, r.frame(), "Error", "Bot token", "Notifications", "Telegram", "not set up")
	if got := read(t, p); strings.Contains(got, "TELEGRAM") {
		t.Fatalf("the choice wrote a Telegram key:\n%s", got)
	}
	r.send("\x03")
	r.finish()
	// the file exists now: no greeting, and a second check is not followed by the question
	r = start(t, &App{Path: p, Size: sized})
	r.wait("Last result")
	lacks(t, r.frame(), "Welcome to")
	r.send("aj\r")
	r.wait("Ports")
	addr2, _ := listener(t)
	r.send(addr2 + "\r\r\r")
	r.wait("Save adds it.")
	r.send("\r")
	r.wait("Saved.")
	lacks(t, r.frame(), "Set up Telegram")
	r.send("\r")
	r.wait("Last result")
	r.send("\x03")
	r.finish()
	// the other choice leads into the Telegram setup
	r = start(t, &App{Path: etcPath(t), Size: sized})
	r.wait("Welcome to")
	r.send("\rj\r")
	r.wait("Ports")
	r.send(addr + "\r\r\r")
	r.wait("Save adds it.")
	r.send("\r")
	r.wait("Saved.")
	r.send("\r")
	r.wait("Set up Telegram")
	r.send("\x1b[A\r") // up to Set up Telegram
	r.wait("Bot token")
	r.send("\x1b") // Esc: the form closes, the list is back
	r.wait("Last result")
	r.send("\x03")
	r.finish()
}

func TestWelcomeFits80x24(t *testing.T) {
	for name, e := range map[string]func(string) string{
		"utf8":  env("TERM", "xterm-256color", "LANG", "C.UTF-8"),
		"ascii": env("TERM", "xterm-256color", "LANG", "C"),
		"vt100": env("TERM", "vt100", "LANG", "C.UTF-8"),
	} {
		t.Run(name, func(t *testing.T) {
			r := start(t, &App{Path: etcPath(t), Size: sized, Getenv: e})
			r.wait("Little Watchdog")
			f := r.frame()
			rs := check80(t, f)
			has(t, f, "Welcome to", "answering.", "Press Enter to add your first check.")
			if name == "utf8" {
				has(t, f, "⣀")
			} else {
				for _, l := range rs { // no dog, and no braille either
					if !isASCII(l) {
						t.Fatalf("not ASCII: %q", l)
					}
				}
			}
			r.send("\x03")
			r.finish()
		})
	}
}

func isASCII(s string) bool { return utf8.RuneCountInString(s) == len(s) }

func TestDogArtIsOneCellWide(t *testing.T) {
	for _, art := range [][]string{dogUni} {
		if len(art) != 9 {
			t.Fatalf("%d rows", len(art))
		}
		for _, l := range art {
			if n := utf8.RuneCountInString(l); n > dogMaxW {
				t.Fatalf("%d cells: %q", n, l)
			}
			for _, r := range l {
				// a space, or braille: one cell wide in every terminal that draws it
				if r != ' ' && (r < 0x2801 || r > 0x28ff) {
					t.Fatalf("%q in %q", r, l)
				}
			}
		}
	}
}

func TestNoDogWithoutUTF8(t *testing.T) {
	for _, e := range []func(string) string{
		env("TERM", "xterm-256color", "LANG", "C"),
		env("TERM", "vt100", "LANG", "C.UTF-8"),
		env("TERM", "linux", "LANG", "C.UTF-8"), // the console has no braille glyphs
		env("TERM", "xterm-256color", "LANG", "C.UTF-8", "NO_COLOR", "1"),
	} {
		th := newTheme(e)
		if (th.dog() != nil) != (e("LANG") == "C.UTF-8" && e("TERM") == "xterm-256color") {
			t.Fatalf("TERM %s LANG %s: dog %v", e("TERM"), e("LANG"), th.dog() != nil)
		}
	}
}

func TestWelcomeSmallTerminalDropsTheDog(t *testing.T) {
	small := func() (int, int) { return 60, 12 }
	r := start(t, &App{Path: etcPath(t), Size: small})
	r.wait("Little Watchdog")
	lacks(t, r.frame(), "⣀")
	has(t, r.frame(), "Press Enter to add your first check.")
	r.send("\x03")
	r.finish()
}

func TestDogOnlyOnTheWelcomeScreen(t *testing.T) {
	r := start(t, &App{Path: fixture(t), Size: sized})
	r.wait("Last result")
	for _, keys := range []string{"", "\r", "\x1b?", "\x1b"} {
		r.send(keys)
		time.Sleep(100 * time.Millisecond)
		lacks(t, r.frame(), "⣀", "⡇")
	}
	r.send("\x03")
	r.finish()
}

func TestDogIsAsTallAsTheText(t *testing.T) {
	r := start(t, &App{Path: etcPath(t), Size: sized})
	r.wait("Little Watchdog")
	rs := check80(t, r.frame())
	first, last := -1, -1
	for i, l := range rs {
		if strings.Contains(l, "Welcome to") {
			first = i
		}
		if strings.Contains(l, "Press Enter to add your first check.") {
			last = i
		}
	}
	if first < 0 || last-first+1 != len(dogUni) {
		t.Fatalf("text rows %d..%d, dog %d rows\n%s", first, last, len(dogUni), r.frame())
	}
	if !strings.ContainsAny(rs[first], "⣿⣾⣼⣀") || !strings.ContainsAny(rs[last], "⣿⠻⡆⡇⠿") {
		t.Fatalf("dog does not span the text:\n%s", r.frame())
	}
	r.send("\x03")
	r.finish()
}
