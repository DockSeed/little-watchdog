// SPDX-FileCopyrightText: the little-watchdog contributors
// SPDX-License-Identifier: MIT

// Package config parses the little-watchdog env file (KEY=value, # comments).
// The file is never handed to a shell.
package config

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultPath = "/etc/little-watchdog/little-watchdog.env"
	EnvPath     = "LITTLE_WATCHDOG_CONFIG"
)

// DefaultStateFile is the state file of a config that names none. A var so that tests can point
// it at a temp directory: no test may read the state of the machine it runs on.
var DefaultStateFile = "/var/lib/little-watchdog/state.json"

// CheckSpec is one HTTP_/TCP_/HOST_/PING_ entry.
type CheckSpec struct {
	Name     string // lower-case check name from the key; with Type the identity of the check
	Type     string // "http", "tcp", "host", "ping"
	Target   string // URL, host:port, or host (ping)
	Contains string // http only
	Label    string // name="..." option: the name shown to people; empty: Name
	Mode     string // http only: "" (0.3 rules: 200-399, no redirects), ModeLenient or ModeStrict
}

// HTTP modes (option mode=): lenient follows redirects and takes any answer below 500,
// strict follows redirects and takes only 2xx. Without mode= the 0.3 rules apply.
const (
	ModeLenient = "lenient"
	ModeStrict  = "strict"
)

// ID is the check's key in the state file, the same for every name= it gets.
func (s CheckSpec) ID() string { return s.Type + ":" + s.Name }

// Shown is the name people see: name= if set, else the name from the key.
func (s CheckSpec) Shown() string { return cmp.Or(s.Label, s.Name) }

// KindWord is a check type in a word people know.
func KindWord(typ string) string {
	return cmp.Or(map[string]string{"ping": "ping", "host": "up check", "tcp": "port", "http": "web"}[typ], typ)
}

// ShortTarget is a target without what must not show: a URL's user info becomes ***@ and its
// query ?...; anything else is returned as it is.
func ShortTarget(t string) string {
	u, err := url.Parse(t)
	if err != nil || u.Scheme == "" || u.Host == "" || u.User == nil && u.RawQuery == "" {
		return t
	}
	s := u.Scheme + "://"
	if u.User != nil {
		s += "***@"
	}
	s += u.Host + u.EscapedPath()
	if u.RawQuery != "" {
		s += "?..."
	}
	return s
}

// The ways to show a check's name, from plain to certain to differ: as given, with its kind,
// with its address (ShortTarget: no password, no query), with its config key.
const (
	nameGiven = iota
	nameKind
	nameTarget
	nameKey
)

func shownAs(s CheckSpec, how int) string {
	switch how {
	case nameKind:
		return s.Shown() + " (" + KindWord(s.Type) + ")"
	case nameTarget:
		return s.Shown() + " (" + ShortTarget(s.Target) + ")"
	case nameKey:
		return s.Shown() + " (" + strings.ToUpper(s.Type+"_"+s.Name) + ")"
	}
	return s.Shown()
}

// Names maps the ID of every check to the name people see, and no two checks get the same.
// Two checks may carry the same name= (the Host form names its ping and its up check after the
// address). A shared name gets the kind in brackets, "nas.lan (ping)" and "nas.lan (up check)";
// where the kind is the same too, the address, "Wiki (http://a.lan/)"; and where even that is
// the same, the config key, which is unique. So the list, little-wd status and an alarm say
// which check is meant. Only what is shown differs: key, name= and history stay.
//
// taken are names in use by something that is no check (the host lines of the list): a check is
// never shown like one of them either.
func Names(cs []CheckSpec, taken ...string) map[string]string {
	how := make([]int, len(cs))
	for again := true; again; {
		again = false
		for _, same := range sharedNames(cs, how, taken) {
			again = moreExact(how, same) || again
		}
	}
	out := make(map[string]string, len(cs))
	for i, s := range cs {
		out[s.ID()] = shownAs(s, how[i])
	}
	return out
}

// sharedNames are the groups of checks (by index) that are shown alike, or like a taken name.
func sharedNames(cs []CheckSpec, how []int, taken []string) (groups [][]int) {
	by := map[string][]int{}
	for i, s := range cs {
		by[shownAs(s, how[i])] = append(by[shownAs(s, how[i])], i)
	}
	for n, g := range by {
		if len(g) > 1 || slices.Contains(taken, n) {
			groups = append(groups, g)
		}
	}
	return groups
}

// moreExact moves the checks of one group to the next way of showing them. A name that already
// carries an addition moves first, so a name typed by the user ("Wiki (web)") stays as typed
// when the addition of another check runs into it. It reports whether anything moved; two
// names with the key cannot be alike, so a group always has something to move.
func moreExact(how []int, same []int) (moved bool) {
	added := slices.ContainsFunc(same, func(i int) bool { return how[i] > nameGiven && how[i] < nameKey })
	for _, i := range same {
		if how[i] < nameKey && (how[i] > nameGiven || !added) {
			how[i]++
			moved = true
		}
	}
	return moved
}

type Config struct {
	Token        string
	ChatID       int64
	APIURL       string
	DeadmanURL   string
	DeadmanEvery time.Duration
	Interval     time.Duration
	FailAfter    int
	RecoverAfter int
	Timeout      time.Duration
	StateFile    string // where the daemon keeps its state: the disk path, or RAMStateFile() when StateInRAM
	StateInRAM   bool   // STATE_IN_RAM=yes: the state lives under /run, no disk writes
	DiskState    string // the state file on disk (STATE_FILE), also while StateInRAM overrides StateFile
	Checks       []CheckSpec
	DiskPaths    []string
	DiskMinFree  float64
	MemMinAvail  float64
	TempMaxC     float64
	TempSensor   string
	CPUMaxPct    float64
	CPUWindow    time.Duration

	Warnings []string // non-fatal findings, to be logged by the caller
}

const telegramBoth = "TELEGRAM_TOKEN and TELEGRAM_CHAT_ID"

// TelegramGap names what Telegram still lacks: "" when token and chat id are both set.
// Without either the daemon runs all the same; its alarms then go to its log only.
func (c *Config) TelegramGap() string {
	switch {
	case c.Token == "" && c.ChatID == 0:
		return telegramBoth
	case c.Token == "":
		return "TELEGRAM_TOKEN"
	case c.ChatID == 0:
		return "TELEGRAM_CHAT_ID"
	}
	return ""
}

// TelegramOff reports that neither token nor chat id is set: Telegram is switched off, which is
// a way to run. One of the two alone is a fault (see TelegramGap).
func (c *Config) TelegramOff() bool { return c.Token == "" && c.ChatID == 0 }

// Error is a fatal config problem with location.
type Error struct {
	Line int
	Key  string
	Msg  string
}

func (e *Error) Error() string {
	if e.Key == "" && e.Line > 0 {
		return fmt.Sprintf("config line %d: %s", e.Line, e.Msg)
	}
	if e.Line > 0 {
		return fmt.Sprintf("config line %d: %s: %s", e.Line, e.Key, e.Msg)
	}
	return fmt.Sprintf("config: %s: %s", e.Key, e.Msg)
}

func Defaults() *Config {
	return &Config{
		APIURL:       "https://api.telegram.org",
		DeadmanEvery: 2 * time.Minute,
		Interval:     60 * time.Second,
		FailAfter:    3,
		RecoverAfter: 2,
		Timeout:      10 * time.Second,
		StateFile:    DefaultStateFile,
		DiskPaths:    []string{"/"},
		DiskMinFree:  10,
		MemMinAvail:  5,
		TempMaxC:     85,
		CPUMaxPct:    90,
		CPUWindow:    15 * time.Minute,
	}
}

var nameRe = regexp.MustCompile(`^[A-Z0-9_]+$`)

// Resolve picks the config path: flag value, then env, then default.
func Resolve(flagVal string) string {
	if flagVal != "" {
		return flagVal
	}
	if v := os.Getenv(EnvPath); v != "" {
		return v
	}
	return DefaultPath
}

// Load reads and parses path and warns about loose permissions.
func Load(path string) (*Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	cfg, err := Parse(f)
	if err != nil {
		return nil, err
	}
	if st, err := f.Stat(); err == nil {
		if w := PermWarning(path, st); w != "" {
			cfg.Warnings = append(cfg.Warnings, w)
		}
	}
	return cfg, nil
}

func parseURL(v string) error {
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("invalid URL %s (expected http:// or https:// URL)", redactURL(v))
	}
	return nil
}

// parseSecureURL is parseURL for URLs that carry a secret: https, or http only to this machine.
func parseSecureURL(v string) error {
	if err := parseURL(v); err != nil {
		return err
	}
	u, _ := url.Parse(v)
	if u.Scheme == "https" || isLoopback(u.Hostname()) {
		return nil
	}
	return fmt.Errorf("URL %s must be https:// (http only to localhost): it carries a secret", redactURL(v))
}

func isLoopback(h string) bool {
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// redactURL hides anything after the scheme://host part (may hold secrets).
func redactURL(v string) string {
	u, err := url.Parse(v)
	if err != nil || u.Host == "" {
		return "<unparsable>"
	}
	return u.Scheme + "://" + u.Host + "/..."
}

// Parse reads the env syntax from r.
func Parse(r io.Reader) (*Config, error) {
	c := Defaults()
	lines := map[string]int{}
	seen := map[string]string{} // check name -> type
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	n := 0
	for sc.Scan() {
		n++
		line := sc.Text()
		if n == 1 {
			line = strings.TrimPrefix(line, "\xef\xbb\xbf")
		}
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)
		if !ok || !nameRe.MatchString(key) {
			return nil, &Error{Line: n, Msg: "expected KEY=value"}
		}
		if prev, dup := lines[key]; dup {
			c.Warnings = append(c.Warnings, fmt.Sprintf("line %d: duplicate key %s (line %d), the last one wins", n, key, prev))
		}
		lines[key] = n
		bad := func(format string, a ...any) error {
			msg := fmt.Sprintf(format, a...)
			if strings.Contains(val, "#") {
				msg += " (comments are only allowed at the start of a line)"
			}
			return &Error{n, key, msg}
		}
		var err error
		switch {
		case key == "TELEGRAM_TOKEN":
			if !strings.Contains(val, ":") || strings.ContainsAny(val, " \t/?#") {
				return nil, bad("invalid token (expected 123456:ABC...)")
			}
			c.Token = val
		case key == "TELEGRAM_CHAT_ID":
			c.ChatID, err = strconv.ParseInt(val, 10, 64)
			if err != nil || c.ChatID == 0 {
				return nil, bad("invalid chat id (expected integer, negative for groups)")
			}
		case key == "TELEGRAM_API_URL":
			if err = parseSecureURL(val); err != nil {
				return nil, bad("%v", err)
			}
			c.APIURL = strings.TrimRight(val, "/")
		case key == "DEADMAN_URL":
			if val != "" {
				if err = parseSecureURL(val); err != nil {
					return nil, bad("%v", err)
				}
			}
			c.DeadmanURL = val
		case key == "DEADMAN_EVERY":
			c.DeadmanEvery, err = time.ParseDuration(val)
			if err != nil || c.DeadmanEvery < time.Minute {
				return nil, bad("invalid value (expected duration like 2m, min 60s)")
			}
		case key == "INTERVAL":
			c.Interval, err = time.ParseDuration(val)
			if err != nil || c.Interval < 10*time.Second {
				return nil, bad("invalid value (expected duration like 60s, min 10s)")
			}
		case key == "TIMEOUT":
			c.Timeout, err = time.ParseDuration(val)
			if err != nil || c.Timeout <= 0 || c.Timeout > 10*time.Minute {
				return nil, bad("invalid value (expected duration like 10s, max 10m)")
			}
		case key == "CPU_WINDOW":
			c.CPUWindow, err = time.ParseDuration(val)
			if err != nil || c.CPUWindow <= 0 {
				return nil, bad("invalid value (expected duration like 15m)")
			}
		case key == "FAIL_AFTER":
			c.FailAfter, err = strconv.Atoi(val)
			if err != nil || c.FailAfter < 1 {
				return nil, bad("invalid value (expected integer >= 1)")
			}
		case key == "RECOVER_AFTER":
			c.RecoverAfter, err = strconv.Atoi(val)
			if err != nil || c.RecoverAfter < 1 {
				return nil, bad("invalid value (expected integer >= 1)")
			}
		case key == "STATE_FILE":
			if !strings.HasPrefix(val, "/") {
				return nil, bad("expected absolute path")
			}
			c.StateFile = val
		case key == "STATE_IN_RAM":
			switch strings.ToLower(val) {
			case "yes", "true", "on", "1":
				c.StateInRAM = true
			case "no", "false", "off", "0", "":
				c.StateInRAM = false
			default:
				return nil, bad("invalid value (expected yes or no)")
			}
		case key == "DISK_PATHS":
			c.DiskPaths = nil
			for _, p := range strings.Split(val, ",") {
				p = strings.TrimSpace(p)
				if p == "" {
					continue
				}
				if !strings.HasPrefix(p, "/") {
					return nil, bad("path is not absolute (expected /a,/b)")
				}
				if p = filepath.Clean(p); !slices.Contains(c.DiskPaths, p) { // "/data" and "/data/" are one disk
					c.DiskPaths = append(c.DiskPaths, p)
				}
			}
		case key == "DISK_MIN_FREE_PCT":
			c.DiskMinFree, err = pct(val, 0, 100)
			if err != nil {
				return nil, bad("%v", err)
			}
		case key == "MEM_MIN_AVAIL_PCT":
			c.MemMinAvail, err = pct(val, 0, 100)
			if err != nil {
				return nil, bad("%v", err)
			}
		case key == "TEMP_MAX_C":
			c.TempMaxC, err = pct(val, 0, 200)
			if err != nil {
				return nil, bad("%v", err)
			}
		case key == "TEMP_SENSOR":
			if val != "" {
				val = filepath.Clean(val)
				if !tempSensorOK(val) {
					return nil, bad("expected a path under /sys/class/thermal/, /sys/class/hwmon/ or /sys/devices/ (a .../temp file)")
				}
			}
			c.TempSensor = val
		case key == "CPU_MAX_PCT":
			c.CPUMaxPct, err = pct(val, 0, 100)
			if err != nil {
				return nil, bad("%v", err)
			}
		case strings.HasPrefix(key, "HTTP_"), strings.HasPrefix(key, "TCP_"), strings.HasPrefix(key, "HOST_"), strings.HasPrefix(key, "PING_"):
			typ, _, _ := strings.Cut(key, "_")
			typ = strings.ToLower(typ)
			name := strings.ToLower(key[len(typ)+1:])
			if name == "" {
				return nil, bad("missing check name after prefix")
			}
			if prev, dup := seen[name]; dup {
				return nil, bad("check name %q already used by a %s check", name, prev)
			}
			spec := CheckSpec{Name: name, Type: typ}
			target, rest := val, ""
			if i := strings.IndexAny(val, " \t"); i >= 0 {
				target, rest = val[:i], val[i:]
			}
			restKey := ""
			if typ == "http" {
				restKey = "contains"
			}
			opts, oerr := parseOpts(rest, restKey)
			if typ == "http" {
				if err = parseURL(target); err != nil {
					return nil, bad("%v (expected `url` or `url contains=TEXT`)", err)
				}
				if oerr != nil {
					return nil, bad("%v (expected `url` or `url contains=TEXT`)", oerr)
				}
			} else if typ == "ping" {
				if err = pingHost(target); err != nil {
					return nil, bad("%v", err)
				}
				if oerr != nil {
					return nil, bad("%v (expected `host`)", oerr)
				}
			} else {
				if err = hostPort(target); err != nil {
					return nil, bad("%v", err)
				}
				if oerr != nil {
					return nil, bad("%v (expected `host:port`)", oerr)
				}
			}
			spec.Target = target
			for _, o := range opts {
				switch {
				case typ == "http" && o.key == "contains":
					if o.val == "" || spec.Contains != "" {
						return nil, bad("contains= needs one non-empty text")
					}
					spec.Contains = o.val
				case o.key == "name":
					if strings.TrimSpace(o.val) == "" {
						return nil, bad("name= needs a non-empty text")
					}
					spec.Label = strings.TrimSpace(o.val)
				case typ == "http" && o.key == "mode":
					if o.val != ModeLenient && o.val != ModeStrict {
						c.Warnings = append(c.Warnings, fmt.Sprintf("line %d: %s: unknown mode %s ignored, the default rules apply", n, key, o.val))
						continue
					}
					spec.Mode = o.val
				default:
					c.Warnings = append(c.Warnings, fmt.Sprintf("line %d: %s: unknown option %s ignored", n, key, o.key))
				}
			}
			seen[name] = typ
			c.Checks = append(c.Checks, spec)
		default:
			c.Warnings = append(c.Warnings, fmt.Sprintf("line %d: unknown key %s ignored", n, key))
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if gap := c.TelegramGap(); gap != "" && gap != telegramBoth {
		c.Warnings = append(c.Warnings, gap+" is missing: no alarms are sent until Telegram is set up (little-wd, Telegram)")
	}
	if c.StateInRAM {
		if _, set := lines["STATE_FILE"]; set {
			c.Warnings = append(c.Warnings, "STATE_FILE is ignored while STATE_IN_RAM=yes")
		}
		c.DiskState, c.StateFile = c.StateFile, RAMStateFile()
	}
	if c.CPUWindow < c.Interval {
		return nil, &Error{Line: lines["CPU_WINDOW"], Key: "CPU_WINDOW", Msg: "must be at least INTERVAL"}
	}
	return c, nil
}

type option struct{ key, val string }

var optKeyRe = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// parseOpts reads the options after a check's target: `key=value` or
// `key="value with blanks"`, separated by blanks. Inside quotes a backslash
// takes the next character as it is. A bare value of restKey runs to the end
// of the line (contains=TEXT as in 0.3.0). A quoted one that does not parse
// (`contains="a":"b"`, `contains="a b`, `contains="a" b`) is taken the same
// way, quotes included.
func parseOpts(s, restKey string) ([]option, error) {
	var out []option
	mark, from := -1, "" // where the last restKey option began
	for {
		s = strings.TrimLeft(s, " \t")
		if s == "" {
			return out, nil
		}
		if restKey != "" && strings.HasPrefix(s, restKey+"=") {
			mark, from = len(out), s[len(restKey)+1:]
		}
		k, v, next, err := parseOpt(s, restKey)
		if err != nil {
			if mark < 0 {
				return nil, err
			}
			return append(out[:mark], option{restKey, from}), nil
		}
		out = append(out, option{k, v})
		s = next
	}
}

// parseOpt reads one option at the start of s: key, value, the text after it.
func parseOpt(s, restKey string) (k, v, next string, err error) {
	eq := strings.IndexByte(s, '=')
	if eq <= 0 || !optKeyRe.MatchString(s[:eq]) {
		return "", "", "", errors.New("unexpected text after the address (options are key=value)")
	}
	k, s = s[:eq], s[eq+1:]
	switch {
	case strings.HasPrefix(s, `"`):
		var b strings.Builder
		i := 1
		for ; i < len(s) && s[i] != '"'; i++ {
			if s[i] == '\\' && i+1 < len(s) {
				i++
			}
			b.WriteByte(s[i])
		}
		if i >= len(s) {
			return k, "", "", fmt.Errorf("option %s: missing closing quote", k)
		}
		v, next = b.String(), s[i+1:]
		if next != "" && next[0] != ' ' && next[0] != '\t' {
			return k, "", "", fmt.Errorf("option %s: expected a blank after the closing quote", k)
		}
		return k, v, next, nil
	case k == restKey:
		return k, s, "", nil
	}
	if i := strings.IndexAny(s, " \t"); i >= 0 {
		return k, s[:i], s[i:], nil
	}
	return k, s, "", nil
}

// Quote writes v as an option value that parseOpts reads back unchanged.
func Quote(v string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(v) + `"`
}

func tempSensorOK(p string) bool {
	for _, pre := range []string{"/sys/class/thermal/", "/sys/class/hwmon/", "/sys/devices/"} {
		if strings.HasPrefix(p, pre) {
			return true
		}
	}
	return false
}

func pct(v string, lo, hi float64) (float64, error) {
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < lo || f > hi {
		return 0, fmt.Errorf("invalid value (expected number %g..%g)", lo, hi)
	}
	return f, nil
}

// pingHost accepts an IP address (v4 or v6) or a host name, no port.
func pingHost(v string) error {
	if net.ParseIP(v) != nil || HostName(v) {
		return nil
	}
	return errors.New("invalid host (expected an IP address or a host name, no port)")
}

var hostRe = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)*\.?$`)

// HostName reports whether v is a plain host name (letters, digits, - and dots).
func HostName(v string) bool { return len(v) <= 253 && hostRe.MatchString(v) }

func hostPort(v string) error {
	i := strings.LastIndex(v, ":")
	if i <= 0 || i == len(v)-1 {
		return errors.New("invalid value (expected host:port)")
	}
	p, err := strconv.Atoi(v[i+1:])
	if err != nil || p < 1 || p > 65535 {
		return errors.New("invalid port (expected 1..65535)")
	}
	if strings.ContainsAny(v[:i], " \t/") {
		return errors.New("invalid host (expected host:port)")
	}
	return nil
}

// ParallelChecks is how many checks run at the same time.
const ParallelChecks = 24

// rounds is the number of checks a round runs (services plus the machine's own).
func (c *Config) rounds() int {
	n := len(c.Checks) + 3
	if c.DiskMinFree > 0 {
		n += len(c.DiskPaths)
	}
	return n
}

// RoundMax is the longest a round of checks can take: each wave of parallel
// checks may need TIMEOUT plus the 0.5 s grace.
func (c *Config) RoundMax() time.Duration {
	waves := (c.rounds() + ParallelChecks - 1) / ParallelChecks
	return time.Duration(waves) * (c.Timeout + 500*time.Millisecond)
}

// StaleAfter is how old a heartbeat may get before the daemon counts as dead:
// two intervals plus the longest round, plus a margin.
func (c *Config) StaleAfter() time.Duration {
	return 2*c.Interval + c.RoundMax() + 30*time.Second
}
