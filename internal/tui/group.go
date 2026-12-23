// SPDX-FileCopyrightText: the little-watchdog contributors
// SPDX-License-Identifier: MIT

package tui

import (
	"net"
	"net/netip"
	"net/url"
	"strings"

	"github.com/DockSeed/little-watchdog/internal/config"
)

// hostOf is the host in a check target (URL, host:port or a bare host), lower case,
// without scheme, port, path or IPv6 brackets; "" if there is none.
func hostOf(target string) string {
	t := strings.TrimSpace(target)
	if strings.Contains(t, "://") {
		u, err := url.Parse(t)
		if err != nil {
			return ""
		}
		t = u.Hostname()
	} else if h, _, err := net.SplitHostPort(t); err == nil {
		t = h
	} else {
		t = strings.TrimSuffix(strings.TrimPrefix(t, "["), "]")
	}
	return strings.TrimSuffix(strings.ToLower(t), ".")
}

// addrOf is a host as the start of an address: IPv6 in brackets, so ":port" can follow.
func addrOf(host string) string {
	if strings.Contains(host, ":") {
		return "[" + host + "]"
	}
	return host
}

// hostLess orders hosts: IPv4 by number, then IPv6, then names alphabetically.
func hostLess(a, b string) bool {
	ia, ea := netip.ParseAddr(a)
	ib, eb := netip.ParseAddr(b)
	switch {
	case ea == nil && eb == nil:
		return ia.Less(ib)
	case ea == nil || eb == nil:
		return ea == nil
	}
	return a < b
}

// hostsOf maps entry IDs to the host of their check in cfg.
func hostsOf(cfg *config.Config) map[string]string {
	hs := map[string]string{}
	if cfg != nil {
		for _, s := range cfg.Checks {
			if h := hostOf(s.Target); h != "" {
				hs[s.ID()] = h
			}
		}
	}
	return hs
}
