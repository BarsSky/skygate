// dataplane_b549.go — B549 (2026-12-05)
//
// THE REPORTED SYMPTOM. A phone worked for weeks and then «перестал работать
// нормально»: `skybars-1` was ONLINE in every page, the ACL allowed it any exit
// node, all four relays were healthy — and yet not one byte of its traffic ever
// left. Measured on the live install:
//
//	tailscale ping 100.64.0.10            → pong ... (122ms)         ← disco works
//	ping -c 5 100.64.0.10                 → 5 sent, 0 received
//	peer rx/tx                            → 0 / 3588 bytes
//	peer LastHandshake                    → 0001-01-01T00:00:00Z      ← NEVER
//
// The cause was outside skygate (headscale 0.29.7 reported a wrong per-peer
// capability version to a Tailscale 1.106 client, so the WireGuard handshake
// never completed; fixed by headscale 0.29.8). The PRODUCT defect this block
// fixes is that NOTHING in skygate could say that: the panel showed «online»
// because the CONTROL plane was connected, while the DATA plane — the only
// thing that carries traffic through an exit node — had never come up.
//
// THE DISTINCTION THIS FILE ENCODES, in one sentence: «online» is a statement
// about the control connection, «WireGuard handshake completed» is the statement
// about traffic, and a device can be the first without ever achieving the second.
//
//	ok        handshake completed within DataPlaneStaleAfter
//	stale     a handshake happened, but not recently — the tunnel has gone quiet
//	never     the peer is ONLINE in the control plane and NO handshake ever
//	          completed: this device cannot use an exit node until its tunnel
//	          is up (a newer client than headscale supports, a VPN slot taken by
//	          another app, or a broken TUN on the client)
//	offline   the control plane already says the node is not online — nothing
//	          to add, and accusing it would be noise
package cluster

import (
	"time"
)

// DataPlaneStaleAfter is how long a completed handshake stays «recent». Chosen
// against the rerun cadence of the page, not against WireGuard: a healthy node
// that carries any traffic re-handshakes at least every two minutes, so a
// quarter of an hour of silence while the control plane says ONLINE is a real
// fact about the tunnel, not a sampling artefact.
const DataPlaneStaleAfter = 15 * time.Minute

// DataPlaneState is the data-plane verdict for one peer.
type DataPlaneState string

const (
	// DataPlaneOK — a handshake completed recently: the tunnel carries traffic.
	DataPlaneOK DataPlaneState = "ok"
	// DataPlaneStale — a handshake happened, but not within DataPlaneStaleAfter.
	DataPlaneStale DataPlaneState = "stale"
	// DataPlaneNever — online in the control plane, never handshaked. THIS is
	// the state the operator's phone was in, and nothing in the product showed it.
	DataPlaneNever DataPlaneState = "never"
	// DataPlaneOffline — the control plane says the node is not online.
	DataPlaneOffline DataPlaneState = "offline"
)

// PeerDataPlane is one peer's data-plane answer plus the evidence behind it, so
// the page can name the measurement instead of only the verdict (the rule B545
// established for the IPv6 path applies here too).
type PeerDataPlane struct {
	State         DataPlaneState
	LastHandshake time.Time
	RxBytes       int64
	TxBytes       int64
	CurAddr       string
	Relay         string
}

// ClassifyPeerDataPlane is the ONE decision. Pure, so every combination is
// testable without a tailnet.
//
// The ORDER is the whole point: «offline» first (nothing to add), then «never»
// (online but no handshake — the dangerous state), then «stale», else «ok».
func ClassifyPeerDataPlane(p TailscalePeer, now time.Time) PeerDataPlane {
	dp := PeerDataPlane{
		LastHandshake: p.LastHandshake,
		RxBytes:       p.RxBytes,
		TxBytes:       p.TxBytes,
		CurAddr:       p.CurAddr,
		Relay:         p.Relay,
	}
	switch {
	case !p.Online:
		dp.State = DataPlaneOffline
	case p.LastHandshake.IsZero():
		dp.State = DataPlaneNever
	case now.Sub(p.LastHandshake) > DataPlaneStaleAfter:
		dp.State = DataPlaneStale
	default:
		dp.State = DataPlaneOK
	}
	return dp
}

// Healthy reports whether the tunnel is usable right now. «never» and «stale»
// are NOT healthy: a device that cannot complete a handshake cannot route
// anything through an exit node, however green its control-plane row looks.
func (s DataPlaneState) Healthy() bool { return s == DataPlaneOK }

// BuildDataPlaneSnapshot maps every peer ADDRESS to its verdict. Both families
// are included: the admin table keys by the device's own IP, and a v6-only node
// must be found by its v6 address (B359's lesson about v6-only peers).
func BuildDataPlaneSnapshot(st *TailscaleStatus, now time.Time) map[string]PeerDataPlane {
	if st == nil {
		return nil
	}
	out := make(map[string]PeerDataPlane, len(st.Peer)*2)
	for _, p := range st.Peer {
		dp := ClassifyPeerDataPlane(p, now)
		for _, ip := range p.Addresses {
			if ip == "" {
				continue
			}
			out[ip] = dp
		}
	}
	return out
}

// NeverConnectedHosts names the peers that are online in the control plane and
// have never handshaked — the list the page's banner shows. Sorted by the caller
// (the page already sorts its rows), and deliberately independent of the
// snapshot map so an empty map cannot mask a non-empty list.
func NeverConnectedHosts(st *TailscaleStatus, now time.Time) []string {
	if st == nil {
		return nil
	}
	var out []string
	for _, p := range st.Peer {
		if ClassifyPeerDataPlane(p, now).State == DataPlaneNever {
			out = append(out, p.Hostname)
		}
	}
	return out
}
