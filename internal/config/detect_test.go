// SPDX-FileCopyrightText: the little-watchdog contributors
// SPDX-License-Identifier: MIT

package config

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestDetect(t *testing.T) {
	// each result is "type target mode name"; a mode or contains of "" is left out
	tests := []struct {
		in   string
		want []string
	}{
		{"192.0.2.12", []string{"ping 192.0.2.12 192.0.2.12"}},
		{" nas.lan ", []string{"ping nas.lan nas.lan"}},
		{"nas", []string{"ping nas nas"}},
		{"fe80::1", []string{"ping fe80::1 fe80::1"}},
		{"[2001:db8::5]", []string{"ping 2001:db8::5 2001:db8::5"}},
		{"192.0.2.12:2283", []string{"tcp 192.0.2.12:2283 192.0.2.12:2283"}},
		{"nas.lan:22", []string{"tcp nas.lan:22 nas.lan:22"}},
		{"nas.lan:22,80,443", []string{"tcp nas.lan:22 nas.lan:22", "tcp nas.lan:80 nas.lan:80", "tcp nas.lan:443 nas.lan:443"}},
		{"nas.lan:22, 80 ,443", []string{"tcp nas.lan:22 nas.lan:22", "tcp nas.lan:80 nas.lan:80", "tcp nas.lan:443 nas.lan:443"}},
		{"nas.lan:80,22,80,022", []string{"tcp nas.lan:80 nas.lan:80", "tcp nas.lan:22 nas.lan:22"}},
		{"[2001:db8::5]:8080", []string{"tcp [2001:db8::5]:8080 [2001:db8::5]:8080"}},
		{"[::1]:22,80", []string{"tcp [::1]:22 [::1]:22", "tcp [::1]:80 [::1]:80"}},
		{"http://nas.lan:8080", []string{"http http://nas.lan:8080 lenient nas.lan:8080"}},
		{"https://example.org", []string{"http https://example.org lenient example.org"}},
		{"https://example.org/", []string{"http https://example.org/ lenient example.org"}},
		{"http://h:8096", []string{"http http://h:8096 lenient h:8096"}},
		{"https://h/health", []string{"http https://h/health strict h/health"}},
		{"https://h/?x=1", []string{"http https://h/?x=1 strict h"}},
		{"192.168.1.5:8080/health", []string{"http http://192.168.1.5:8080/health strict 192.168.1.5:8080/health"}},
	}
	for _, tt := range tests {
		ws, err := Detect(tt.in)
		var got []string
		for _, w := range ws {
			g := w.Type + " " + w.Target + " "
			if w.Mode != "" {
				g += w.Mode + " "
			}
			got = append(got, g+w.Name)
		}
		if err != nil || !slices.Equal(got, tt.want) {
			t.Errorf("%q: %q %v, want %q", tt.in, got, err, tt.want)
		}
	}
	for _, in := range []string{"", "a b", "host:0", "host:99999", "host:x", "ftp://h/", "http://", "bad_host!", "h:",
		"h:22,", "h:,22", "h:22,abc", "h:22,0", "h:22,70000", "h:22,,80", "[::1]:22,x", "h:22 80"} {
		if ws, err := Detect(in); err == nil {
			t.Errorf("%q: no error, %+v", in, ws)
		}
	}
	// the message names the bad port
	if _, err := Detect("h:22,70000"); err == nil || !strings.Contains(err.Error(), `"70000"`) {
		t.Errorf("bad port not named: %v", err)
	}
}

// The constructors Thema 2 uses: the type is chosen, never guessed from the typed form.
func TestWatchConstructors(t *testing.T) {
	f := &File{}
	var ws []Watch
	add := func(w Watch, err error) {
		if err != nil {
			t.Fatal(err)
		}
		ws = append(ws, w)
	}
	add(PingWatch("nas.lan"))
	t1, err := TCPWatches("nas.lan", []int{22, 80})
	if err != nil {
		t.Fatal(err)
	}
	ws = append(ws, t1...)
	add(HostWatch("nas.lan", 22))
	add(HTTPWatch("http://nas.lan:8080", ModeLenient, ""))
	add(HTTPWatch("http://nas.lan/x", ModeLenient, "")) // chosen mode wins over the path
	add(HTTPWatch("http://nas.lan/", ModeStrict, `say "hi"`))
	for _, w := range ws {
		f.Set(FreeKey(f, w.Type, w.Name), w.Value(w.Name))
	}
	// a name is one name across all prefixes: the host and web checks get _2
	want := `PING_NAS_LAN=nas.lan name="nas.lan"
TCP_NAS_LAN_22=nas.lan:22 name="nas.lan:22"
TCP_NAS_LAN_80=nas.lan:80 name="nas.lan:80"
HOST_NAS_LAN_22_2=nas.lan:22 name="nas.lan:22"
HTTP_NAS_LAN_8080=http://nas.lan:8080 name="nas.lan:8080" mode=lenient
HTTP_NAS_LAN_X=http://nas.lan/x name="nas.lan/x" mode=lenient
HTTP_NAS_LAN_2=http://nas.lan/ name="nas.lan" mode=strict contains="say \"hi\""
`
	if f.Text() != want {
		t.Errorf("\n%s\nwant\n%s", f.Text(), want)
	}
	if c, err := Parse(strings.NewReader(f.Text())); err != nil || len(c.Warnings) != 0 || len(c.Checks) != 7 || c.Checks[6].Contains != `say "hi"` {
		t.Errorf("does not read back: %v %v", err, c)
	}
	for _, bad := range []func() error{
		func() error { _, err := PingWatch("a b"); return err },
		func() error { _, err := TCPWatches("h", nil); return err },
		func() error { _, err := TCPWatches("h", []int{0}); return err },
		func() error { _, err := HostWatch("h", 70000); return err },
		func() error { _, err := HTTPWatch("h:80", "", ""); return err },
		func() error { _, err := HTTPWatch("http://h", "loose", ""); return err },
	} {
		if bad() == nil {
			t.Error("bad input taken")
		}
	}
}

func TestKeyName(t *testing.T) {
	for in, want := range map[string]string{
		"Immich Fotos":   "IMMICH_FOTOS",
		"Größe über Maß": "GROESSE_UEBER_MASS",
		"ÄÖÜ":            "AEOEUE",
		"example.org":    "EXAMPLE_ORG",
		"  --a--b--  ":   "A_B",
		"192.168.1.5:22": "192_168_1_5_22",
		"Café":           "CAF",
		"???":            "",
		"":               "",
	} {
		if got := KeyName(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestFreeKey(t *testing.T) {
	f := &File{lines: []string{"HTTP_IMMICH=http://h", "TCP_IMMICH_2=h:1", "PING_CHECK_1=h", "# HTTP_FREE=x"}}
	for _, tt := range []struct{ typ, name, want string }{
		{"http", "Immich", "HTTP_IMMICH_3"},
		{"ping", "immich", "PING_IMMICH_3"},
		{"ping", "Free", "PING_FREE"},
		{"http", "?!", "HTTP_CHECK_2"},
		{"http", "example.org", "HTTP_EXAMPLE_ORG"},
	} {
		if got := FreeKey(f, tt.typ, tt.name); got != tt.want {
			t.Errorf("%s %q: %s, want %s", tt.typ, tt.name, got, tt.want)
		}
	}
}

// What the form writes reads back as the same check, name and all.
func TestWatchRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.env")
	f, _ := OpenFile(p)
	for _, in := range []struct{ addr, name string }{
		{"192.0.2.12:2283", `Immich "Fotos" \ ä`},
		{"192.0.2.12", ""},
		{"https://example.org/health", "Health"},
		{"http://192.0.2.12:8096", ""},
		{"nas.lan:22,80", ""},
	} {
		ws, err := Detect(in.addr)
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range ws {
			name := in.name
			if name == "" {
				name = w.Name
			}
			f.Set(FreeKey(f, w.Type, name), w.Value(name))
		}
	}
	if err := f.Save(); err != nil {
		t.Fatal(err)
	}
	f, _ = OpenFile(p)
	c, err := Parse(strings.NewReader(f.Text()))
	if err != nil || len(c.Warnings) != 0 {
		t.Fatal(err, c.Warnings)
	}
	want := []CheckSpec{
		{Name: "immich_fotos_ae", Type: "tcp", Target: "192.0.2.12:2283", Label: `Immich "Fotos" \ ä`},
		{Name: "192_0_2_12", Type: "ping", Target: "192.0.2.12", Label: "192.0.2.12"},
		{Name: "health", Type: "http", Target: "https://example.org/health", Label: "Health", Mode: "strict"},
		{Name: "192_0_2_12_8096", Type: "http", Target: "http://192.0.2.12:8096", Label: "192.0.2.12:8096", Mode: "lenient"},
		{Name: "nas_lan_22", Type: "tcp", Target: "nas.lan:22", Label: "nas.lan:22"},
		{Name: "nas_lan_80", Type: "tcp", Target: "nas.lan:80", Label: "nas.lan:80"},
	}
	if len(c.Checks) != len(want) {
		t.Fatalf("%d checks, want %d", len(c.Checks), len(want))
	}
	for i, s := range c.Checks {
		if s != want[i] {
			t.Errorf("%d: %+v, want %+v", i, s, want[i])
		}
	}
	// a config from before: HTTP_ lines keep their rule, name and so their state ID
	old := `HTTP_IMMICH=http://192.0.2.9:2283 name="Immich Fotos" mode=lenient` + "\n"
	oc, err := Parse(strings.NewReader(old))
	if err != nil || len(oc.Warnings) != 0 || len(oc.Checks) != 1 || oc.Checks[0] != (CheckSpec{Name: "immich", Type: "http", Target: "http://192.0.2.9:2283", Label: "Immich Fotos", Mode: "lenient"}) {
		t.Errorf("old HTTP_ line changed: %v %+v", err, oc)
	}
	if !strings.Contains(f.Text(), `TCP_IMMICH_FOTOS_AE=192.0.2.12:2283 name="Immich \"Fotos\" \\ ä"`+"\n") {
		t.Fatal(f.Text())
	}
}

// Two checks may carry the same name= (the Host form names its ping and its up check after the
// address). What people see then says the kind; the specs, and so keys and history, stay.
func TestNamesTellSharedNamesApart(t *testing.T) {
	in := "PING_PI=pi.lan name=\"pi.lan\"\nHOST_PI_2=pi.lan:22 name=\"pi.lan\"\nTCP_PI_22=pi.lan:22 name=\"pi.lan:22\"\n" +
		"HTTP_WIKI=http://pi.lan/ name=\"Wiki\"\nTCP_WIKI_2=pi.lan:80 name=\"Wiki\"\nPING_NAS=nas.lan\n"
	c, err := Parse(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"ping:pi": "pi.lan (ping)", "host:pi_2": "pi.lan (up check)", "tcp:pi_22": "pi.lan:22",
		"http:wiki": "Wiki (web)", "tcp:wiki_2": "Wiki (port)", "ping:nas": "nas"}
	got := Names(c.Checks)
	if len(got) != len(want) {
		t.Fatalf("%v", got)
	}
	for id, n := range want {
		if got[id] != n {
			t.Errorf("%s: %q, want %q", id, got[id], n)
		}
	}
	if c.Checks[0].Shown() != "pi.lan" || c.Checks[0].ID() != "ping:pi" {
		t.Fatalf("the spec changed: %+v", c.Checks[0])
	}
}

// Every shown name is unique in a valid config, whatever names it gives: the kind tells two
// checks apart, then the address, then the key. A password or a query never shows.
func TestNamesAreUnique(t *testing.T) {
	for _, c := range []struct {
		in    string
		want  map[string]string // some of the names, by ID
		taken []string          // names of host lines
	}{
		{"HTTP_A=http://a.lan/ name=\"Wiki\"\nHTTP_B=http://b.lan:8080/x name=\"Wiki\"\n",
			map[string]string{"http:a": "Wiki (http://a.lan/)", "http:b": "Wiki (http://b.lan:8080/x)"}, nil},
		{"TCP_A=nas.lan:22 name=\"NAS\"\nTCP_B=nas.lan:80 name=\"NAS\"\nPING_C=nas.lan name=\"NAS\"\n",
			map[string]string{"tcp:a": "NAS (nas.lan:22)", "tcp:b": "NAS (nas.lan:80)", "ping:c": "NAS (ping)"}, nil},
		{"HTTP_A=http://u:secret1@a.lan/?key=secret2 name=\"Wiki\"\nHTTP_B=http://b.lan/ name=\"Wiki\"\n",
			map[string]string{"http:a": "Wiki (http://***@a.lan/?...)", "http:b": "Wiki (http://b.lan/)"}, nil},
		{"HTTP_A=http://u:secret1@a.lan/ name=\"Wiki\"\nHTTP_B=http://u:secret2@a.lan/ name=\"Wiki\"\n", // the address shown is the same
			map[string]string{"http:a": "Wiki (HTTP_A)", "http:b": "Wiki (HTTP_B)"}, nil},
		{"HTTP_A=http://a.lan/ name=\"Wiki\"\nTCP_B=a.lan:80 name=\"Wiki\"\nPING_C=a.lan name=\"Wiki (web)\"\n", // a real name like a suffixed one
			map[string]string{"ping:c": "Wiki (web)", "tcp:b": "Wiki (port)", "http:a": "Wiki (http://a.lan/)"}, nil},
		{"HTTP_A=http://a.lan/ name=\"W\"\nHTTP_B=http://b.lan/ name=\"W\"\nPING_C=c.lan name=\"W (http://a.lan/)\"\nPING_D=d.lan name=\"W (HTTP_A)\"\n", nil, nil},
		{"PING_A=a.lan\nPING_B=b.lan name=\"a\"\nHOST_C=a.lan:22 name=\"a (ping)\"\nTCP_D=a.lan:22 name=\"a\"\nTCP_E=a.lan:23 name=\"a\"\n", nil, nil},
		{"PING_A=pi.lan name=\"pi.lan\"\nTCP_B=pi.lan:22 name=\"pi.lan (ping)\"\nHOST_C=pi.lan:22 name=\"pi.lan\"\n", // like their host line
			map[string]string{"ping:a": "pi.lan (pi.lan)", "tcp:b": "pi.lan (ping)", "host:c": "pi.lan (up check)"}, []string{"pi.lan"}},
		{"PING_A=pi.lan name=\"pi.lan\"\nTCP_B=pi.lan:22\n", map[string]string{"ping:a": "pi.lan (ping)", "tcp:b": "b"}, []string{"pi.lan"}},
	} {
		cfg, err := Parse(strings.NewReader(c.in))
		if err != nil {
			t.Fatalf("%q: %v", c.in, err)
		}
		got := Names(cfg.Checks, c.taken...)
		seen := map[string]string{}
		for _, n := range c.taken {
			seen[n] = "a host line"
		}
		for _, s := range cfg.Checks {
			n := got[s.ID()]
			if other, dup := seen[n]; dup || n == "" || !strings.HasPrefix(n, s.Shown()) {
				t.Errorf("%q: %s is shown as %q, like %s", c.in, s.ID(), n, other)
			}
			seen[n] = s.ID()
			if strings.Contains(n, "secret") {
				t.Errorf("%q: %q gives a secret away", c.in, n)
			}
		}
		for id, n := range c.want {
			if got[id] != n {
				t.Errorf("%q: %s is %q, want %q", c.in, id, got[id], n)
			}
		}
	}
}
