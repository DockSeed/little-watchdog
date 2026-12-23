// SPDX-FileCopyrightText: the little-watchdog contributors
// SPDX-License-Identifier: MIT

package config

import (
	"fmt"
	"os"
	"os/user"
	"strconv"
	"strings"
	"syscall"
)

// Group may edit the config; variable so tests need no such group.
var Group = "little-wd"

// PermWarning reports a mode that lets others read the token: any "other" bit,
// or group bits while the file's group is not Group.
func PermWarning(path string, st os.FileInfo) string {
	m := st.Mode().Perm()
	if m&0o007 != 0 {
		return fmt.Sprintf("%s has mode %04o, readable by others (it contains the bot token)", path, m)
	}
	if m&0o070 == 0 {
		return ""
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		if g, err := user.LookupGroup(Group); err == nil && strconv.Itoa(int(sys.Gid)) == g.Gid {
			return ""
		}
	}
	return fmt.Sprintf("%s has mode %04o, readable by a group other than %s (it contains the bot token)", path, m, Group)
}

// Hooks for the group lookup; tests replace them.
var (
	GroupFile     = "/etc/group"
	CurrentUser   = func() string { return currentUser() }
	ProcessGroups = os.Getgroups
)

func currentUser() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	if n := os.Getenv("USER"); n != "" {
		return n
	}
	return "YOUR_USER"
}

// groupMembers returns the gid and member list of Group from GroupFile.
func groupMembers() (gid int, members []string, ok bool) {
	b, err := os.ReadFile(GroupFile)
	if err != nil {
		return 0, nil, false
	}
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Split(l, ":")
		if len(f) >= 4 && f[0] == Group {
			g, err := strconv.Atoi(f[2])
			return g, strings.Split(f[3], ","), err == nil
		}
	}
	return 0, nil, false
}

// NeedGroupText says what to do to get write access to the config: the exact
// command, or, if the group database already lists the user, to log in again.
func NeedGroupText() string {
	name := CurrentUser()
	if gid, members, ok := groupMembers(); ok {
		active := os.Getgid() == gid
		if gs, err := ProcessGroups(); err == nil {
			for _, g := range gs {
				active = active || g == gid
			}
		}
		for _, m := range members {
			if m == name && !active {
				return "you are in the group " + Group + ", but this login does not know it yet: log out and in again, then run little-wd"
			}
		}
	}
	return "needs group " + Group + ": sudo usermod -aG " + Group + " " + name + ", then log out and in again"
}
