// SPDX-FileCopyrightText: the little-watchdog contributors
// SPDX-License-Identifier: MIT

package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// Watch is what an address typed into the form becomes: a check type, its target and options.
type Watch struct {
	Type     string // "ping", "tcp", "host" or "http"
	Target   string // host for ping, host:port for tcp and host, URL for http
	Mode     string // http: ModeLenient or ModeStrict
	Contains string // http: text the page must contain
	Name     string // the name the address suggests, for an empty name field
}

// Detect turns an address into one or more checks, without asking what kind they are:
//
//   - an IP address or host name: ping
//   - host:port, or host:22,80,443: one TCP check per port (the connection opens)
//   - a URL without a path: web, lenient (redirects followed, any answer below 500)
//   - a URL with a path, or host:port/path: web, strict (redirects followed, only 2xx)
//
// Blanks after a comma in a port list are fine; a port named twice counts once.
func Detect(addr string) ([]Watch, error) {
	a := strings.TrimSpace(addr)
	if !strings.Contains(a, "://") {
		a = commaBlanks.Replace(a) // 22, 80
	}
	switch {
	case a == "":
		return nil, errors.New("type an address, for example 192.168.1.10, 192.168.1.10:22,80 or https://example.org/health")
	case strings.ContainsAny(a, " \t"):
		return nil, errors.New("an address has no blanks")
	}
	if !strings.Contains(a, "://") && strings.Contains(a, "/") {
		a = "http://" + a // 192.168.1.10:8080/health
	}
	if strings.Contains(a, "://") {
		w, err := HTTPWatch(a, "", "")
		return []Watch{w}, err
	}
	if h, p, err := net.SplitHostPort(a); err == nil {
		ports, err := ParsePorts(p)
		if err != nil {
			return nil, err
		}
		return TCPWatches(h, ports)
	}
	h := strings.TrimSuffix(strings.TrimPrefix(a, "["), "]") // [fe80::1] without a port
	if net.ParseIP(h) == nil && !HostName(h) {
		if i := strings.LastIndex(h, ":"); i > 0 && !strings.Contains(h[:i], ":") {
			if _, err := ParsePorts(h[i+1:]); err != nil {
				return nil, err
			}
		}
		return nil, fmt.Errorf("%q is not an IP address or a host name", h)
	}
	w, err := PingWatch(h)
	return []Watch{w}, err
}

var commaBlanks = strings.NewReplacer(", ", ",", " ,", ",")

func hostOK(h string) error {
	if net.ParseIP(h) == nil && !HostName(h) {
		return fmt.Errorf("%q is not an IP address or a host name", h)
	}
	return nil
}

// PingWatch is a ping check for host (an IP address or a host name, no port).
func PingWatch(host string) (Watch, error) {
	if err := hostOK(host); err != nil {
		return Watch{}, err
	}
	return Watch{Type: "ping", Target: host, Name: host}, nil
}

// TCPWatches is one TCP check per port on host, in the given order, a port named twice once.
func TCPWatches(host string, ports []int) ([]Watch, error) {
	if err := hostOK(host); err != nil {
		return nil, err
	}
	if len(ports) == 0 {
		return nil, errors.New("type a port from 1 to 65535")
	}
	var out []Watch
	seen := map[int]bool{}
	for _, p := range ports {
		if err := portOK(strconv.Itoa(p)); err != nil {
			return nil, err
		}
		if seen[p] {
			continue
		}
		seen[p] = true
		hp := net.JoinHostPort(host, strconv.Itoa(p))
		out = append(out, Watch{Type: "tcp", Target: hp, Name: hp})
	}
	return out, nil
}

// HostWatch is a host check: the port answers, or refuses the connection (host is up).
func HostWatch(host string, port int) (Watch, error) {
	ws, err := TCPWatches(host, []int{port})
	if err != nil {
		return Watch{}, err
	}
	w := ws[0]
	w.Type = "host"
	return w, nil
}

// HTTPWatch is a web check for a full URL. mode is ModeLenient, ModeStrict or, if empty,
// the one the URL suggests (strict with a path or query, else lenient). contains, if not
// empty, is text the page must have.
func HTTPWatch(rawURL, mode, contains string) (Watch, error) {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return Watch{}, errors.New("a web address starts with http:// or https://, for example https://example.org")
	}
	if p := u.Port(); p != "" {
		if err := portOK(p); err != nil {
			return Watch{}, err
		}
	}
	if mode == "" {
		mode = ModeLenient
		if (u.Path != "" && u.Path != "/") || u.RawQuery != "" {
			mode = ModeStrict
		}
	}
	if mode != ModeLenient && mode != ModeStrict {
		return Watch{}, fmt.Errorf("mode %q: use %s or %s", mode, ModeLenient, ModeStrict)
	}
	return Watch{Type: "http", Target: rawURL, Mode: mode, Contains: contains,
		Name: strings.TrimSuffix(u.Host+u.EscapedPath(), "/")}, nil
}

// ParsePorts reads a port list such as "22,80,443" (blanks after commas are fine) into
// numbers; each must be 1 to 65535. A port named twice stays in the list, TCPWatches folds it.
func ParsePorts(s string) ([]int, error) {
	var out []int
	for _, f := range strings.Split(s, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			return nil, fmt.Errorf("port list %q has an empty entry: use numbers from 1 to 65535 separated by commas", s)
		}
		if err := portOK(f); err != nil {
			return nil, err
		}
		n, _ := strconv.Atoi(f)
		out = append(out, n)
	}
	return out, nil
}

func portOK(p string) error {
	if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("port %q: use a number from 1 to 65535", p)
	}
	return nil
}

var umlaut = strings.NewReplacer("ä", "ae", "ö", "oe", "ü", "ue", "ß", "ss")

// KeyName turns a free name into the part of a config key after the prefix (upper case):
// ä→ae ö→oe ü→ue ß→ss, everything else that is not a-z or 0-9 becomes _, runs of _ are one.
// It may be empty.
func KeyName(name string) string {
	var b strings.Builder
	under := false
	for _, r := range umlaut.Replace(strings.ToLower(name)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			under = false
		} else if !under {
			b.WriteByte('_')
			under = true
		}
	}
	return strings.ToUpper(strings.Trim(b.String(), "_"))
}

// Prefixes are the key prefixes of the service checks; one name can only be used by one of them.
var Prefixes = []string{"HTTP_", "TCP_", "HOST_", "PING_"}

// FreeKey is the config key for a new check of type typ named name: the key name, with
// _2, _3 ... if the name is taken by any check in f; an empty key name becomes CHECK_N.
func FreeKey(f *File, typ, name string) string {
	taken := func(n string) bool {
		for _, p := range Prefixes {
			if f.Has(p + n) {
				return true
			}
		}
		return false
	}
	base := KeyName(name)
	if base == "" {
		for i := 1; ; i++ {
			if n := "CHECK_" + strconv.Itoa(i); !taken(n) {
				return strings.ToUpper(typ) + "_" + n
			}
		}
	}
	n := base
	for i := 2; taken(n); i++ {
		n = base + "_" + strconv.Itoa(i)
	}
	return strings.ToUpper(typ) + "_" + n
}

// Value is the config value for w shown as name: target, name="...", the mode and contains.
func (w Watch) Value(name string) string {
	v := w.Target + " name=" + Quote(name)
	if w.Mode != "" {
		v += " mode=" + w.Mode
	}
	if w.Contains != "" {
		v += " contains=" + Quote(w.Contains) // last: a bare contains= would take the rest of the line
	}
	return v
}
