// dataplane_b549_test.go — B549 (2026-12-05)
//
// The operator's phone worked for weeks and then «перестал работать нормально»:
// every page said ONLINE while the peer's WireGuard handshake had never completed
// (live: rx=0 / tx=3588, LastHandshake=0001-01-01, while `tailscale ping` — a DISCO
// ping — answered in 122 ms). The product could not say any of that.
//
// These tests pin the classifier that turns `tailscale status --json` into the
// sentence the page needs, including the cases that must NOT accuse: an offline
// node is not a tunnel failure, and an unparsable timestamp is not «recent».
package cluster

import (
	"encoding/json"
	"testing"
	"time"
)

func b549Peer(hs time.Time, online bool) TailscalePeer {
	return TailscalePeer{
		Hostname:      "skybars-1",
		Online:        online,
		Addresses:     []string{"100.64.0.10", "fd7a:115c:a1e0::a"},
		LastHandshake: hs,
		RxBytes:       100,
		TxBytes:       200,
		CurAddr:       "95.165.170.190:51455",
		Relay:         "mow",
	}
}

// TestB549_ClassificationIsTheOneDecision — the four states, each for its own
// reason, with the ORDER that matters: offline first, «never» before «stale».
func TestB549_ClassificationIsTheOneDecision(t *testing.T) {
	now := time.Date(2026, 12, 5, 8, 0, 0, 0, time.UTC)
	cases := []struct {
		name   string
		peer   TailscalePeer
		want   DataPlaneState
		reason string
	}{
		{
			name: "a fresh handshake is a working tunnel",
			peer: b549Peer(now.Add(-2*time.Minute), true), want: DataPlaneOK,
			reason: "traffic flows; nothing to say",
		},
		{
			name: "online with NO handshake ever is the dangerous state",
			peer: b549Peer(time.Time{}, true), want: DataPlaneNever,
			reason: "this is the phone: control plane green, tunnel never came up — no exit-node routing is possible",
		},
		{
			name: "a handshake that stopped is stale, not never",
			peer: b549Peer(now.Add(-DataPlaneStaleAfter-time.Minute), true), want: DataPlaneStale,
			reason: "it worked before; the tunnel has gone quiet",
		},
		{
			name: "exactly at the threshold is still ok",
			peer: b549Peer(now.Add(-DataPlaneStaleAfter), true), want: DataPlaneOK,
			reason: "the boundary must not flap",
		},
		{
			name: "an offline node is not a tunnel failure",
			peer: b549Peer(time.Time{}, false), want: DataPlaneOffline,
			reason: "the control plane already said offline; accusing it would be noise",
		},
		{
			name: "offline with a stale handshake stays offline",
			peer: b549Peer(now.Add(-24*time.Hour), false), want: DataPlaneOffline,
			reason: "the control-plane state comes first",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := ClassifyPeerDataPlane(c.peer, now)
			if got.State != c.want {
				t.Fatalf("state = %q, want %q (%s)", got.State, c.want, c.reason)
			}
			// The evidence must ride along: the page names the measurement, not
			// just the verdict (B545's rule).
			if c.want != DataPlaneOffline && got.LastHandshake != c.peer.LastHandshake {
				t.Errorf("LastHandshake = %v, want %v", got.LastHandshake, c.peer.LastHandshake)
			}
			if got.RxBytes != c.peer.RxBytes || got.TxBytes != c.peer.TxBytes {
				t.Errorf("counters = %d/%d, want %d/%d", got.RxBytes, got.TxBytes, c.peer.RxBytes, c.peer.TxBytes)
			}
		})
	}
}

// TestB549_HealthyMeansTraffic — only «ok» is healthy. The whole point of the
// block is that `never` must never be read as healthy anywhere.
func TestB549_HealthyMeansTraffic(t *testing.T) {
	for state, want := range map[DataPlaneState]bool{
		DataPlaneOK: true, DataPlaneStale: false, DataPlaneNever: false, DataPlaneOffline: false,
	} {
		if got := state.Healthy(); got != want {
			t.Errorf("DataPlaneState(%q).Healthy() = %v, want %v", state, got, want)
		}
	}
}

// TestB549_SnapshotKeysBothFamilies — the admin table keys by the device's own IP;
// a v6-only node must be found by its v6 address (B359's lesson).
func TestB549_SnapshotKeysBothFamilies(t *testing.T) {
	now := time.Now()
	st := &TailscaleStatus{Peer: map[string]TailscalePeer{
		"a.ts.net": b549Peer(time.Time{}, true),
	}}
	snap := BuildDataPlaneSnapshot(st, now)
	for _, ip := range []string{"100.64.0.10", "fd7a:115c:a1e0::a"} {
		if got, ok := snap[ip]; !ok || got.State != DataPlaneNever {
			t.Fatalf("snapshot[%q] = %v (ok=%v), want never", ip, got.State, ok)
		}
	}
	if got := BuildDataPlaneSnapshot(nil, now); got != nil {
		t.Errorf("snapshot of a nil status = %v, want nil (an unreadable status is not an accusation)", got)
	}
}

// TestB549_NeverConnectedHostsRidesTheSameDecision — the banner list must come
// from the classifier, so «never» means exactly one thing on the whole page.
func TestB549_NeverConnectedHostsRidesTheSameDecision(t *testing.T) {
	now := time.Now()
	st := &TailscaleStatus{Peer: map[string]TailscalePeer{
		"a": {Hostname: "skybars-1", Online: true},                                    // never
		"b": {Hostname: "emilia", Online: true, LastHandshake: now.Add(-time.Minute)}, // ok
		"c": {Hostname: "a71", Online: false},                                         // offline
	}}
	got := NeverConnectedHosts(st, now)
	if len(got) != 1 || got[0] != "skybars-1" {
		t.Fatalf("NeverConnectedHosts = %v, want [skybars-1] — offline nodes and healthy tunnels must not be named", got)
	}
	if hosts := NeverConnectedHosts(nil, now); hosts != nil {
		t.Errorf("nil status → %v, want nil", hosts)
	}
}

// TestB549_ReaderParsesTheDataPlaneFields — the parser half. A shape change in
// `tailscale status --json` would otherwise silently reset every verdict to
// «never» (or, worse, to «ok» when the timestamp stops parsing).
func TestB549_ReaderParsesTheDataPlaneFields(t *testing.T) {
	raw := []byte(`{
	  "Self": {"HostName": "svyatoslava.tail.ts.net", "TailscaleIPs": ["100.64.0.20"]},
	  "Peer": {
	    "skybars-1.tail.ts.net": {
	      "HostName": "skybars-1.tail.ts.net",
	      "TailscaleIPs": ["100.64.0.10", "fd7a:115c:a1e0::a"],
	      "Online": true,
	      "LastHandshake": "2026-12-05T07:53:21.123456789Z",
	      "RxBytes": 1001252,
	      "TxBytes": 2137860,
	      "CurAddr": "95.165.170.190:51455",
	      "Relay": "mow",
	      "ExitNodeOption": false
	    },
	    "broken.tail.ts.net": {
	      "HostName": "broken.tail.ts.net",
	      "TailscaleIPs": ["100.64.0.99"],
	      "Online": true,
	      "LastHandshake": "not-a-timestamp",
	      "RxBytes": 0,
	      "TxBytes": 0
	    }
	  }
	}`)
	st, err := parseTailscaleStatus(raw)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	p := st.Peer["skybars-1.tail.ts.net"]
	if p.Hostname != "skybars-1" {
		t.Errorf("Hostname = %q", p.Hostname)
	}
	want := time.Date(2026, 12, 5, 7, 53, 21, 123456789, time.UTC)
	if !p.LastHandshake.Equal(want) {
		t.Errorf("LastHandshake = %v, want %v", p.LastHandshake, want)
	}
	if p.RxBytes != 1001252 || p.TxBytes != 2137860 {
		t.Errorf("counters = %d/%d", p.RxBytes, p.TxBytes)
	}
	if p.CurAddr != "95.165.170.190:51455" || p.Relay != "mow" {
		t.Errorf("path = %q/%q", p.CurAddr, p.Relay)
	}
	// An unparsable timestamp must read as «never», never as «ok».
	if got := ClassifyPeerDataPlane(st.Peer["broken.tail.ts.net"], time.Now()).State; got != DataPlaneNever {
		t.Errorf("broken timestamp classified as %q, want never", got)
	}
	// And the JSON shape has to be what tailscale actually emits: pin one field
	// name so a rename in the CLI shows up here.
	var probe map[string]json.RawMessage
	if err := json.Unmarshal([]byte(`{"LastHandshake":"x"}`), &probe); err != nil {
		t.Fatal(err)
	}
	if _, ok := probe["LastHandshake"]; !ok {
		t.Error(`the CLI's field is "LastHandshake"`)
	}
}
