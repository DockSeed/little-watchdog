// SPDX-FileCopyrightText: the little-watchdog contributors
// SPDX-License-Identifier: MIT

package tui

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/DockSeed/little-watchdog/internal/state"
)

func TestQuitAsksFirstAndEscDoesNotQuit(t *testing.T) {
	r := start(t, &App{Path: fixture(t), Size: sized})
	r.wait("Last result")
	r.send("\x1b") // Esc is back or close: in the list there is nothing to go back to
	time.Sleep(100 * time.Millisecond)
	if r.restored.Load() {
		t.Fatal("quit on Esc")
	}
	r.send("q")
	r.wait("Quit little-wd?")
	has(t, r.frame(), "keeps running in the background", "[ Quit ]  [ Cancel ]")
	r.send("\x1b") // Esc cancels
	r.waitNot("Quit little-wd?")
	if r.restored.Load() {
		t.Fatal("quit on Esc")
	}
	r.send("q\r") // Enter on the default button quits
	r.finish()
}

func TestSinceCountsFromTheDaemonStartAfterARestart(t *testing.T) {
	sf := writeState(t,
		ent{"cpu", "cpu", "OK", "5%", 0, time.Time{}, time.Time{}},
		ent{"http", "photos", "FAIL", "refused", 3, time.Now().Add(-2 * time.Hour), time.Time{}})
	// the OK began 29 s ago; pretend the daemon started 10 s ago
	started := time.Now().Add(-10 * time.Second)
	b, _ := os.ReadFile(sf)
	foot := `,"footprint":{"started":"` + started.Format(time.RFC3339) + `","at":"` + time.Now().Format(time.RFC3339) + `","writes":1}}`
	os.WriteFile(sf, []byte(strings.TrimSuffix(string(b), "}")+foot), 0o600)
	state.Beat(sf, time.Now())
	r := start(t, &App{Path: newCfg(t, "STATE_FILE="+sf+"\nHTTP_PHOTOS=http://p/\n"), Size: sized})
	r.wait("cpu: OK since the service start at " + hm(started))
	rs := check80(t, r.frame())
	has(t, rs[3], "cpu", hm(started))
	hasAt(t, rs[8], -2*time.Hour) // a failure keeps its first failed check
	r.send("\x03")
	r.finish()
}

func TestStatusDimsAWarmUpPlaceholder(t *testing.T) {
	sf := writeState(t,
		ent{"cpu", "cpu", "OK", "first value in 1 min", 0, time.Time{}, time.Time{}},
		ent{"tcp", "dns", "OK", "port open, 0 ms", 0, time.Time{}, time.Time{}})
	b, _ := os.ReadFile(sf)
	os.WriteFile(sf, []byte(strings.Replace(string(b), `"value":"first value in 1 min"`, `"value":"first value in 1 min","no_value":true`, 1)), 0o600)
	state.Beat(sf, time.Now())
	r := start(t, &App{Path: newCfg(t, "STATE_FILE="+sf+"\nTCP_DNS=h:53\n"), Size: sized})
	r.wait("collecting the average")
	has(t, r.raw(), "38;5;252;48;5;240mcollecting the average") // sFocusDim on the bar
	r.send("jjjj")                                              // memory, disk, temperature, dns
	r.wait("dns: OK")
	has(t, r.raw(), "38;5;245;48;5;234mcollecting the average") // sRowDim
	if strings.Contains(r.raw(), "38;5;245;48;5;234mopen in 0ms") {
		t.Fatal("a measured value is dimmed")
	}
	r.send("\x03")
	r.finish()
}

func TestQuitDialogIgnoresLetterKeys(t *testing.T) {
	r := start(t, &App{Path: fixture(t), Size: sized})
	r.wait("Last result")
	r.send("qjy")
	r.wait("Quit little-wd?")
	time.Sleep(100 * time.Millisecond)
	if r.restored.Load() {
		t.Fatal("a letter quit")
	}
	r.send("\x1b")
	r.waitNot("Quit little-wd?")
	r.send("\x03")
	r.finish()
}

func TestUnstableDetailsSayWhenAndHowManyTries(t *testing.T) {
	sf := writeState(t, ent{"http", "nas", "OK", "x", 1, time.Now().Add(-2 * time.Hour), time.Time{}})
	state.Beat(sf, time.Now())
	r := start(t, &App{Path: newCfg(t, "STATE_FILE="+sf+"\nHTTP_NAS=http://b/\n"), Size: sized})
	r.send("jjjj\r") // memory, disk, temperature, nas; the details
	r.wait("Address")
	has(t, flat(r.frame()), "checking since "+hm(time.Now().Add(-2*time.Hour)), "the last try failed (1 of 3).", "FAIL is shown after 3 failed tries in a row.")
	r.send("\x03")
	r.finish()
}

func TestHelpFitsALowTerminal(t *testing.T) {
	r := start(t, &App{Path: fixture(t), Size: func() (int, int) { return 80, 16 }})
	r.wait("Last result")
	r.send("?")
	r.wait("never quits")
	rs := checkSize(t, r.frame(), 80, 16)
	has(t, rs[15], "Esc back")                    // the keys line is not drawn over
	lacks(t, r.frame(), "Since: when that state") // a low terminal gets the keys only
	r.send("\x03")
	r.finish()
}
