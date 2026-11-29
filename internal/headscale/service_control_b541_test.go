// service_control_b541_test.go — B541 (2026-11-29).
//
// THE OPERATOR'S SCREENSHOT: «Имя управления указывает НЕ на этот хост. Клиенты tailnet не могут
// достучаться до headscale» — on an install where the service was healthy, the API answered
// (0.29.7) and the shown "control address" was `http://127.0.0.1:50444`.
//
// The card had compared the PANEL's own API pipe (`HEADSCALE_URL`) with the host's address list.
// `localAddrs()` SKIPS loopback interfaces by design (it is the list shown as "this host's
// addresses"), so a loopback API address could never be recognised as this host: on every native
// install (panel + headscale on one machine, talking over loopback) the verdict was red by
// construction, about an address no client ever dials.
//
// These tests pin the split: APIURL is what the panel dials, ControlURL is what CLIENTS dial, the
// claim is only made when the install actually names a client-facing URL, loopback counts as this
// host, and a name that resolves ONLY to loopback is its own (real) defect.
package headscale

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// b541HostProbe is the operator's host shape: systemd unit present and active, one public IPv4,
// one tailnet IPv4, one docker bridge — and NO loopback, exactly like localAddrs().
func b541HostProbe(lookup func(string) ([]string, error), env map[string]string) ServiceProbe {
	return ServiceProbe{
		Run: func(_ context.Context, name string, args ...string) (string, error) {
			switch {
			case name == "systemctl" && len(args) > 0 && args[0] == "list-unit-files":
				return "headscale.service enabled\n", nil
			case name == "systemctl" && len(args) > 0 && args[0] == "show":
				return "ActiveState=active\nSubState=running\nActiveEnterTimestamp=Fri 2026-11-29 19:00:00 UTC\nNRestarts=0\n", nil
			}
			return "", os.ErrNotExist
		},
		LookPath: func(n string) (string, error) {
			if n == "systemctl" {
				return "/bin/systemctl", nil
			}
			return "", os.ErrNotExist
		},
		LookupHost: func(_ context.Context, host string) ([]string, error) { return lookup(host) },
		LocalAddrs: func() []string {
			return []string{"100.64.0.20", "172.17.0.1", "45.15.185.140", "2a12:5940:deeb::2"}
		},
		Getenv: func(k string) string { return env[k] },
	}
}

// TestB541_LoopbackAPIIsNotAClientMismatch is the screenshot itself: a loopback API address and
// no configured client name must NOT produce a red claim.
func TestB541_LoopbackAPIIsNotAClientMismatch(t *testing.T) {
	probe := b541HostProbe(func(string) ([]string, error) { return []string{"127.0.0.1"}, nil }, nil)
	c := &Client{BaseURL: "http://127.0.0.1:50444"}
	f := c.CollectServiceFacts(context.Background(), probe)

	if f.APIURL != "http://127.0.0.1:50444" {
		t.Fatalf("APIURL = %q — the panel's own API address must be reported as such", f.APIURL)
	}
	if f.ControlURL != "" {
		t.Errorf("ControlURL = %q — the API address must NEVER be presented as the client-facing one", f.ControlURL)
	}
	if !f.ClientUnmeasured {
		t.Error("ClientUnmeasured = false — with no client-facing URL configured the panel measured only its own pipe")
	}
	if f.NameMismatch {
		t.Error("NameMismatch = true — this is the false alarm from the operator's screenshot (loopback API address)")
	}
	if f.LoopbackOnly {
		t.Error("LoopbackOnly = true — that flag is about the CLIENT-facing name, which is unknown here")
	}
	for _, r := range f.Remediations {
		if r.Key == "client_unmeasured" {
			return
		}
	}
	t.Error("no client_unmeasured remediation — the page would leave the operator without the one instruction that makes this measurable")
}

// TestB541_ClientNameFromEnvironment drives the source order and the two genuine verdicts.
func TestB541_ClientNameFromEnvironment(t *testing.T) {
	cases := []struct {
		name         string
		env          map[string]string
		lookup       []string
		wantSource   string
		wantMismatch bool
		wantLoopback bool
	}{
		{
			name:       "control url env, name resolves to this host",
			env:        map[string]string{"SKYGATE_CONTROL_URL": "https://head.example.com"},
			lookup:     []string{"45.15.185.140"},
			wantSource: "control_url_env",
		},
		{
			name:         "control url env, stale A record (the 2026-11-27 incident)",
			env:          map[string]string{"SKYGATE_CONTROL_URL": "https://head.example.com"},
			lookup:       []string{"45.152.198.217"},
			wantSource:   "control_url_env",
			wantMismatch: true,
		},
		{
			name:         "client name is loopback — real defect, its own flag",
			env:          map[string]string{"SKYGATE_CONTROL_URL": "http://127.0.0.1:50444"},
			lookup:       []string{"127.0.0.1"},
			wantSource:   "control_url_env",
			wantLoopback: true,
		},
		{
			name:       "falls through to headscale env name",
			env:        map[string]string{"HEADSCALE_SERVER_URL": "https://hs.example.com"},
			lookup:     []string{"45.15.185.140"},
			wantSource: "headscale_server_url_env",
		},
		{
			name:       "falls through to login server",
			env:        map[string]string{"SKYGATE_TS_LOGIN_SERVER": "https://login.example.com"},
			lookup:     []string{"45.15.185.140"},
			wantSource: "login_server_env",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			probe := b541HostProbe(func(string) ([]string, error) { return c.lookup, nil }, c.env)
			f := (&Client{BaseURL: "http://127.0.0.1:50444"}).CollectServiceFacts(context.Background(), probe)
			if f.ClientSource != c.wantSource {
				t.Errorf("ClientSource = %q, want %q", f.ClientSource, c.wantSource)
			}
			if f.NameMismatch != c.wantMismatch {
				t.Errorf("NameMismatch = %v, want %v", f.NameMismatch, c.wantMismatch)
			}
			if f.LoopbackOnly != c.wantLoopback {
				t.Errorf("LoopbackOnly = %v, want %v", f.LoopbackOnly, c.wantLoopback)
			}
			if f.ClientUnmeasured {
				t.Error("ClientUnmeasured = true although a client-facing URL is configured")
			}
		})
	}
}

// TestB541_ClientNameFromHeadscaleConfig — the last source: headscale's own `server_url`.
func TestB541_ClientNameFromHeadscaleConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	cfg := strings.Join([]string{
		"# headscale config",
		"server_url: https://head.example.com",
		"listen_addr: 127.0.0.1:8080",
		"oidc:",
		"  providers:",
		"    server_url: https://oidc.example.com", // nested: NOT the control plane
		"policy:",
		"  mode: file",
	}, "\n")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	probe := b541HostProbe(func(string) ([]string, error) { return []string{"45.15.185.140"}, nil },
		map[string]string{"SKYGATE_HEADSCALE_CONFIG": path})
	f := (&Client{BaseURL: "http://127.0.0.1:50444"}).CollectServiceFacts(context.Background(), probe)
	if f.ClientSource != "headscale_config" {
		t.Fatalf("ClientSource = %q, want headscale_config", f.ClientSource)
	}
	if f.ControlURL != "https://head.example.com" {
		t.Errorf("ControlURL = %q, want the TOP-LEVEL server_url (not the OIDC one)", f.ControlURL)
	}
	if f.NameMismatch {
		t.Error("NameMismatch = true although the client name resolves to this host")
	}
}

// TestB541_ParseServerURL pins the parser's two rules: top level only, never the OIDC block.
func TestB541_ParseServerURL(t *testing.T) {
	cases := []struct{ name, cfg, want string }{
		{"plain", "server_url: https://head.example.com\npolicy:\n  mode: file\n", "https://head.example.com"},
		{"quoted with comment", "server_url: 'https://head.example.com'  # public\n", "https://head.example.com"},
		{"absent", "listen_addr: 127.0.0.1:8080\n", ""},
		{"nested only", "oidc:\n  providers:\n    server_url: https://oidc.example.com\n", ""},
		{"empty value", "server_url:\n", ""},
	}
	for _, c := range cases {
		if got := parseHeadscaleServerURL(c.cfg); got != c.want {
			t.Errorf("%s: parseHeadscaleServerURL = %q, want %q", c.name, got, c.want)
		}
	}
}

// TestB541_OwnedAddrsIncludesLoopback is the root fix: the ownership question must know that
// 127.0.0.1 belongs to this host, even though the display list omits loopback by design.
func TestB541_OwnedAddrsIncludesLoopback(t *testing.T) {
	owned := OwnedAddrs([]string{"45.15.185.140"})
	if !b541Contains(owned, "127.0.0.1") || !b541Contains(owned, "::1") {
		t.Fatalf("OwnedAddrs = %v — loopback must be part of 'this host'", owned)
	}
	if ControlNamePointsElsewhere([]string{"127.0.0.1"}, owned) {
		t.Error("a name resolving to 127.0.0.1 was called 'elsewhere' — that is exactly the false alarm B541 fixes")
	}
	if !ControlNamePointsElsewhere([]string{"203.0.113.9"}, owned) {
		t.Error("a name resolving to a foreign address must still be reported")
	}
}

// TestB541_DnsFixIsOfferedEvenWhenTheAPIIsFine pins the second half of the screenshot: the page
// shouted about clients while «Что делать» offered nothing, because the remediation sat inside
// `if !f.APIOK`. The API being reachable is not a reason to hide the DNS instruction.
func TestB541_DnsFixIsOfferedEvenWhenTheAPIIsFine(t *testing.T) {
	f := ServiceFacts{
		Manager: "systemd", Unit: "headscale", State: ServiceRunning, APIOK: true,
		APIURL: "http://127.0.0.1:50444", ControlURL: "https://head.example.com",
		ControlHost: "head.example.com", ClientSource: "control_url_env",
		LocalIPs: []string{"45.15.185.140"}, ResolvedIPs: []string{"45.152.198.217"},
		NameMismatch: true,
	}
	var keys []string
	for _, r := range DeriveServiceRemediations(f) {
		keys = append(keys, r.Key)
	}
	if !b541Contains(keys, "dns_mismatch") {
		t.Fatalf("remediations = %v — the DNS fix is missing while the page reports a name mismatch and the API answers", keys)
	}
	// And the curl command it hands out must point at the API the panel dials.
	for _, r := range DeriveServiceRemediations(f) {
		if r.Key != "dns_mismatch" {
			continue
		}
		joined := strings.Join(r.Commands, "\n")
		if strings.Contains(joined, "https://head.example.com/health") {
			t.Error("the DNS remediation curls the CLIENT name — the panel's own API address is the one that answers")
		}
	}
}

func b541Contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}
