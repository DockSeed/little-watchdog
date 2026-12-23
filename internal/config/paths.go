// SPDX-FileCopyrightText: the little-watchdog contributors
// SPDX-License-Identifier: MIT

package config

import (
	"os"
	"strings"
)

// OtherStateFile is the state file of the other mode: where the daemon still writes right
// after the switch, until its next cycle moves the state.
func (c *Config) OtherStateFile() string {
	if c.StateInRAM {
		return c.DiskState
	}
	return RAMStateFile()
}

// RuntimeDir is the unit's RuntimeDirectory= (systemd exports it as RUNTIME_DIRECTORY to the
// daemon). set is false without it: readers (the UI) then look in /run/little-watchdog, but the
// daemon writes nowhere below it, because that directory belongs to the installed service.
func RuntimeDir() (dir string, set bool) {
	if v := os.Getenv("RUNTIME_DIRECTORY"); strings.HasPrefix(v, "/") {
		return strings.TrimRight(v, "/"), true
	}
	return "/run/little-watchdog", false
}

// RAMStateFile is the state file in RAM mode, and the name the heartbeat and the fine history
// take their place from (<it>.alive, <it>.fine) in either mode.
func RAMStateFile() string {
	dir, _ := RuntimeDir()
	return dir + "/state.json"
}

// LenientStateFile returns the state file from a config that may be invalid elsewhere
// (STATE_FILE, or RAMStateFile() with STATE_IN_RAM=yes), or def.
func LenientStateFile(path, def string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return def
	}
	ram := false
	for _, l := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(l), "=")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch strings.TrimSpace(k) {
		case "STATE_FILE":
			if strings.HasPrefix(v, "/") {
				def = v
			}
		case "STATE_IN_RAM":
			switch strings.ToLower(v) {
			case "yes", "true", "on", "1":
				ram = true
			case "no", "false", "off", "0", "":
				ram = false
			}
		}
	}
	if ram {
		return RAMStateFile()
	}
	return def
}
