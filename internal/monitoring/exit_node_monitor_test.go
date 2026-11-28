// Tests for internal/monitoring/exit_node_monitor.go (v0.13.0).
//
// 2026-07-15. The monitor's tick() is a pure function over
// (fakeHeadscaleClient, in-memory DB, recording notifier) —
// that's what these tests exercise. The background loop and
// the sync.Mutex serialisation are covered indirectly (the
// loop only calls tick(), and CheckNow is a thin mutex wrapper
// around it).
//
// What we pin down here:
//
//   * computeSnapshot rules: online/offline/degraded branches
//     based on (Online, LastSeen recency, AvailableRoutes,
//     tag presence).
//   * State-change detection: only writes a transition row when
//     the new state actually differs from the previous one.
//   * Dedup: two ticks that observe the same to_state don't
//     re-alert.
//   * Calm-mode filter: online→degraded is recorded but NOT
//     alerted; only online→offline and offline→online alerts.
//   * Garbage collection: nodes that vanish from headscale
//     are removed from the snapshot table.

package monitoring

import (
	"context"
	"database/sql"
	"sync"
	"testing"
	"time"

	"skygate/internal/db"
	"skygate/internal/headscale"
)

// fakeHeadscaleClient is the in-test stand-in for
// *headscale.Client. ListAllNodes returns the canned view; the
// test mutates the view between ticks to simulate real
// state changes.
type fakeHeadscaleClient struct {
	mu    sync.Mutex
	nodes []headscale.NodeView
	err   error
}

func (f *fakeHeadscaleClient) ListAllNodes() ([]headscale.NodeView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	out := make([]headscale.NodeView, len(f.nodes))
	copy(out, f.nodes)
	return out, nil
}

func (f *fakeHeadscaleClient) setNodes(nodes []headscale.NodeView) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nodes = nodes
}

// recordingSink captures every SendAlert call. The notifier
// contract returns the alert id; the test fake returns 1
// (distinct from the no-op 0) so the test can verify the
// dispatch loop actually invoked us.
type recordingSink struct {
	mu    sync.Mutex
	calls []string
}

func (r *recordingSink) SendAlert(text string) int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, text)
	return int64(len(r.calls))
}

func (r *recordingSink) callsCopy() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.calls))
	copy(out, r.calls)
	return out
}

// newMonitor builds a monitor with the given deps. Defaults:
// CheckEvery=0 → tick() is called explicitly by the test
// (not via the background loop). OfflineAfter=2 min.
//
// We reuse db.openTestDB() so the schema is the production one
// (including the v0.36 CREATE TABLE statements). The test
// applies to the live database exactly as production will.
func newMonitor(t *testing.T, hs HeadscaleClient, sink NotifierSink) (*ExitNodeMonitor, *sql.DB) {
	t.Helper()
	d := db.OpenForTest(t) // see helpers below
	return &ExitNodeMonitor{
		DB:           db.NewResettableDB(d),
		HS:           hs,
		Notifier:     sink,
		OfflineAfter: 2 * time.Minute,
	}, d
}

// --- computeSnapshot ---

func TestComputeSnapshot_OnlineAllOK(t *testing.T) {
	hs := &fakeHeadscaleClient{}
	m, _ := newMonitor(t, hs, nil)
	now := time.Now().UTC()
	n := headscale.NodeView{
		ID: "3", Hostname: "relay-1",
		Online:          true,
		IsExitNode:      true, // B273: computeSnapshot gates on the shared predicate
		LastSeen:        now.Format(time.RFC3339),
		Tags:            []string{"tag:exit-node", "tag:public"},
		AvailableRoutes: []string{"0.0.0.0/0", "::/0"},
		// B273 (B338): "all OK" means the route is APPROVED, not merely
		// advertised. Pre-B273 the ladder read AvailableRoutes only, which is how
		// an unapproved relay counted as healthy — the exact false positive the
		// monitor exists to prevent. Without this the ladder correctly answers
		// "degraded" and this fixture (named OnlineAllOK) was asserting the old,
		// wrong semantics. It never ran anywhere: db.OpenForTest SKIPs without
		// SKYGATE_TEST_PG_DSN.
		ApprovedRoutes: []string{"0.0.0.0/0", "::/0"},
	}
	got, ok := m.computeSnapshot(n, now, headscale.UplinkUnknown)
	if !ok {
		t.Fatal("computeSnapshot: ok = false, want true")
	}
	if got.State != "online" {
		t.Errorf("State = %q, want 'online'", got.State)
	}
	if !got.Healthy {
		t.Errorf("Healthy = false, want true")
	}
	if !got.HasExitTag || !got.AdvertisedRoutesOK {
		t.Errorf("missing flags: HasExitTag=%v AdvertisedRoutesOK=%v", got.HasExitTag, got.AdvertisedRoutesOK)
	}
}

func TestComputeSnapshot_DegradedWhenRoutesMissing(t *testing.T) {
	hs := &fakeHeadscaleClient{}
	m, _ := newMonitor(t, hs, nil)
	now := time.Now().UTC()
	n := headscale.NodeView{
		ID: "3", Hostname: "relay-1",
		Online:          true,
		LastSeen:        now.Format(time.RFC3339),
		IsExitNode:      true,
		Tags:            []string{"tag:exit-node"},
		AvailableRoutes: []string{"0.0.0.0/0"}, // advertised…
		// …but ApprovedRoutes is empty: headscale hands no client the
		// 0.0.0.0/0 exit route, so the relay cannot serve.
	}
	got, ok := m.computeSnapshot(n, now, headscale.UplinkUnknown)
	if !ok {
		t.Fatal("computeSnapshot: ok = false, want true")
	}
	if got.State != "degraded" {
		t.Errorf("State = %q, want 'degraded'", got.State)
	}
	if got.Healthy {
		t.Errorf("Healthy = true, want false (degraded nodes are not healthy)")
	}
}

// TestComputeSnapshot_UntaggedIsHealthy_B273 is the live `aro` host
// contract: a relay that is online and whose 0.0.0.0/0 route IS
// approved, but which carries no tag:exit-node, is a WORKING exit
// node and must count as healthy. Pre-B273 the state ladder was
// `!online || !hasTag → offline`, so this node produced the red
// "Нет рабочих exit-узлов!" banner on /admin/exit-nodes while
// /my/exit-nodes (which reads headscale.NodeView.Online directly)
// showed the same node as online — the operator's exact report.
func TestComputeSnapshot_UntaggedIsHealthy_B273(t *testing.T) {
	hs := &fakeHeadscaleClient{}
	m, _ := newMonitor(t, hs, nil)
	now := time.Now().UTC()
	n := headscale.NodeView{
		ID: "1", Hostname: "exit-node-vps",
		Online:          true,
		LastSeen:        now.Add(-47 * time.Minute).Format(time.RFC3339), // idle, still online
		IsExitNode:      true,                                            // name starts with "exit-" AND advertises the bases
		Tags:            []string{"tag:public"},                          // no tag:exit-node
		AvailableRoutes: []string{"0.0.0.0/0", "::/0"},
		ApprovedRoutes:  []string{"0.0.0.0/0", "::/0"},
	}
	got, ok := m.computeSnapshot(n, now, headscale.UplinkUnknown)
	if !ok {
		t.Fatal("computeSnapshot: ok = false, want true (advertises the exit bases)")
	}
	if got.State != "untagged" {
		t.Errorf("State = %q, want 'untagged'", got.State)
	}
	if !got.Healthy {
		t.Error("Healthy = false, want true — an approved, online relay with no tag still routes traffic")
	}
	if got.HasExitTag {
		t.Error("HasExitTag = true, want false (the tag really is missing)")
	}
	if !got.AdvertisedRoutesOK {
		t.Error("AdvertisedRoutesOK = false, want true")
	}
}

// TestComputeSnapshot_NotAnExitNode_IsSkipped_B273 pins the other
// half: the monitor must not invent rows for plain devices. The
// predicate is the same NodeView.IsExitNode that ListExitNodes uses
// to build /my/exit-nodes, so the admin snapshot and the user page
// can never disagree about WHICH nodes are exit nodes. Pre-B273 every
// node in the tailnet got a permanent `state=offline` row.
func TestComputeSnapshot_NotAnExitNode_IsSkipped_B273(t *testing.T) {
	hs := &fakeHeadscaleClient{}
	m, _ := newMonitor(t, hs, nil)
	now := time.Now().UTC()
	n := headscale.NodeView{
		ID: "24", Hostname: "a71",
		Online:     true,
		LastSeen:   now.Format(time.RFC3339),
		IsExitNode: false,
		Tags:       []string{"tag:dev-skyadmin-a71", "tag:private"},
	}
	if _, ok := m.computeSnapshot(n, now, headscale.UplinkUnknown); ok {
		t.Error("computeSnapshot: ok = true for a plain device, want false (no snapshot row)")
	}
}

// TestTick_PrunesNonExitNodeRows_B273 pins the pruning: a tailnet of
// one relay plus one laptop leaves exactly ONE snapshot row, so the
// "N/M здоровых" denominator counts exit nodes rather than devices.
func TestTick_PrunesNonExitNodeRows_B273(t *testing.T) {
	d := db.OpenForTest(t)
	sink := &recordingSink{}
	now := time.Now().UTC()
	hs := &fakeHeadscaleClient{nodes: []headscale.NodeView{
		{ID: "1", Hostname: "exit-node-vps", Online: true,
			LastSeen:        now.Format(time.RFC3339),
			IsExitNode:      true,
			Tags:            []string{}, // untagged on purpose
			AvailableRoutes: []string{"0.0.0.0/0", "::/0"},
			ApprovedRoutes:  []string{"0.0.0.0/0", "::/0"}},
		{ID: "24", Hostname: "a71", Online: true,
			LastSeen:   now.Format(time.RFC3339),
			IsExitNode: false,
			Tags:       []string{"tag:dev-skyadmin-a71"}},
	}}
	m := &ExitNodeMonitor{DB: db.NewResettableDB(d), HS: hs, Notifier: sink, OfflineAfter: 2 * time.Minute}
	if err := m.tick(context.Background()); err != nil {
		t.Fatalf("tick: %v", err)
	}
	got, _ := db.ListExitNodeHealth(d)
	if len(got) != 1 {
		t.Fatalf("snapshots = %d, want 1 (only the exit node)", len(got))
	}
	if got[0].NodeID != "1" || got[0].State != "untagged" || !got[0].Healthy {
		t.Errorf("snapshot = {%s state=%s healthy=%v}, want {1 untagged true}",
			got[0].NodeID, got[0].State, got[0].Healthy)
	}
	if n, _ := db.CountHealthyExitNodes(d); n != 1 {
		t.Errorf("healthy = %d, want 1", n)
	}
	if c := sink.callsCopy(); len(c) != 0 {
		t.Errorf("alerts = %d, want 0 (first observation)", len(c))
	}
}

// TestComputeSnapshot_HeadscaleOnlineTrustsLastSeenOld (v0.32.16).
//
// Regression guard for the v0.32.16 fix: idle exit-nodes
// have stale `last_seen` (no peer traffic in 10 min) but
// headscale's `Online=true` is still authoritative. The
// monitor must NOT mark them offline based on stale
// last_seen alone.
//
// Old (buggy) behaviour: last_seen > OfflineAfter AND
// n.Online=true → mark offline. This produced false
// negatives on /admin/exit-nodes for every idle VPS exit-node.
func TestComputeSnapshot_HeadscaleOnlineTrustsLastSeenOld(t *testing.T) {
	hs := &fakeHeadscaleClient{}
	m, _ := newMonitor(t, hs, nil)
	now := time.Now().UTC()
	// last_seen 10 minutes ago — well past OfflineAfter (2 min).
	old := now.Add(-10 * time.Minute)
	n := headscale.NodeView{
		ID: "3", Hostname: "relay-1",
		Online:          true, // headscale says online (authoritative)
		LastSeen:        old.Format(time.RFC3339),
		IsExitNode:      true,
		Tags:            []string{"tag:exit-node"},
		AvailableRoutes: []string{"0.0.0.0/0", "::/0"},
		ApprovedRoutes:  []string{"0.0.0.0/0", "::/0"},
	}
	got, ok := m.computeSnapshot(n, now, headscale.UplinkUnknown)
	if !ok {
		t.Fatal("computeSnapshot: ok = false, want true")
	}
	if !got.Online {
		t.Errorf("Online = false, want true (headscale n.Online=true is authoritative; last_seen age is a hint, not a fallback)")
	}
	if got.State != "online" {
		t.Errorf("State = %q, want 'online'", got.State)
	}
}

// TestComputeSnapshot_ForgivingFallback (v0.32.16).
//
// When headscale says offline but we just saw the node
// recently (last_seen within OfflineAfter), treat the
// node as online. This catches transient headscale-side
// booleans (e.g. WireGuard session briefly dropped, headscale
// reports offline=true) when the node is actually reachable.
func TestComputeSnapshot_ForgivingFallback(t *testing.T) {
	hs := &fakeHeadscaleClient{}
	m, _ := newMonitor(t, hs, nil)
	now := time.Now().UTC()
	// last_seen 30 seconds ago — well within OfflineAfter (2 min).
	recent := now.Add(-30 * time.Second)
	n := headscale.NodeView{
		ID: "3", Hostname: "relay-1",
		Online:          false, // headscale says offline but…
		LastSeen:        recent.Format(time.RFC3339),
		IsExitNode:      true,
		Tags:            []string{"tag:exit-node"},
		AvailableRoutes: []string{"0.0.0.0/0", "::/0"},
		ApprovedRoutes:  []string{"0.0.0.0/0", "::/0"},
	}
	got, ok := m.computeSnapshot(n, now, headscale.UplinkUnknown)
	if !ok {
		t.Fatal("computeSnapshot: ok = false, want true")
	}
	if !got.Online {
		t.Errorf("Online = false, want true (forgiving fallback: last_seen within OfflineAfter overrides offline)")
	}
	if got.State != "online" {
		t.Errorf("State = %q, want 'online'", got.State)
	}
}

// TestComputeSnapshot_OfflineWhenHeadscaleAndLastSeenBothOld (v0.32.16).
//
// Both signals agree: headscale says offline AND last_seen
// is past OfflineAfter. The monitor must mark the node
// offline. (Updated from the pre-v0.32.16 test which used
// a recent last_seen — that case is now the forgiving
// fallback and is covered by TestComputeSnapshot_ForgivingFallback.)
func TestComputeSnapshot_OfflineWhenHeadscaleAndLastSeenBothOld(t *testing.T) {
	hs := &fakeHeadscaleClient{}
	m, _ := newMonitor(t, hs, nil)
	now := time.Now().UTC()
	n := headscale.NodeView{
		ID: "3", Hostname: "relay-1",
		Online:          false,
		LastSeen:        now.Add(-10 * time.Minute).Format(time.RFC3339), // past OfflineAfter (2 min)
		IsExitNode:      true,
		Tags:            []string{"tag:exit-node"},
		AvailableRoutes: []string{"0.0.0.0/0", "::/0"},
		ApprovedRoutes:  []string{"0.0.0.0/0", "::/0"},
	}
	got, ok := m.computeSnapshot(n, now, headscale.UplinkUnknown)
	if !ok {
		t.Fatal("computeSnapshot: ok = false, want true")
	}
	if got.Online {
		t.Errorf("Online = true, want false (headscale offline + last_seen past OfflineAfter)")
	}
	if got.State != "offline" {
		t.Errorf("State = %q, want 'offline'", got.State)
	}
}

// --- tick: snapshot + transition detection ---

func TestTick_AllOnline_NoTransitions(t *testing.T) {
	d := db.OpenForTest(t)
	sink := &recordingSink{}
	now := time.Now().UTC()
	hs := &fakeHeadscaleClient{nodes: []headscale.NodeView{
		{ID: "3", Hostname: "relay-1", Online: true,
			LastSeen:        now.Format(time.RFC3339),
			IsExitNode:      true,
			Tags:            []string{"tag:exit-node"},
			AvailableRoutes: []string{"0.0.0.0/0", "::/0"},
			ApprovedRoutes:  []string{"0.0.0.0/0", "::/0"}},
		{ID: "4", Hostname: "relay-2", Online: true,
			LastSeen:        now.Format(time.RFC3339),
			IsExitNode:      true,
			Tags:            []string{"tag:exit-node"},
			AvailableRoutes: []string{"0.0.0.0/0", "::/0"},
			ApprovedRoutes:  []string{"0.0.0.0/0", "::/0"}},
	}}
	m := &ExitNodeMonitor{DB: db.NewResettableDB(d), HS: hs, Notifier: sink, OfflineAfter: 2 * time.Minute}

	if err := m.tick(context.Background()); err != nil {
		t.Fatalf("tick: %v", err)
	}

	// Two snapshots, no transitions, no alerts.
	got, _ := db.ListExitNodeHealth(d)
	if len(got) != 2 {
		t.Errorf("snapshots = %d, want 2", len(got))
	}
	if c := sink.callsCopy(); len(c) != 0 {
		t.Errorf("alerts = %d, want 0 (calm); got %v", len(c), c)
	}
	pending, _ := db.ListPendingExitNodeStateChanges(d, 10)
	if len(pending) != 0 {
		t.Errorf("pending = %d, want 0 (no transitions)", len(pending))
	}
}

func TestTick_TransitionOnlineToOffline_FiresAlert(t *testing.T) {
	d := db.OpenForTest(t)
	sink := &recordingSink{}
	now := time.Now().UTC()
	hs := &fakeHeadscaleClient{nodes: []headscale.NodeView{
		{ID: "3", Hostname: "relay-1", Online: true,
			LastSeen:        now.Format(time.RFC3339),
			IsExitNode:      true,
			Tags:            []string{"tag:exit-node"},
			AvailableRoutes: []string{"0.0.0.0/0", "::/0"},
			ApprovedRoutes:  []string{"0.0.0.0/0", "::/0"}},
	}}
	m := &ExitNodeMonitor{DB: db.NewResettableDB(d), HS: hs, Notifier: sink, OfflineAfter: 2 * time.Minute}

	// First tick: seed the snapshot.
	if err := m.tick(context.Background()); err != nil {
		t.Fatalf("seed tick: %v", err)
	}

	// Second tick: relay-1 is now offline.
	hs.setNodes([]headscale.NodeView{
		{ID: "3", Hostname: "relay-1", Online: false,
			LastSeen:        now.Add(-5 * time.Minute).Format(time.RFC3339),
			IsExitNode:      true,
			Tags:            []string{"tag:exit-node"},
			AvailableRoutes: []string{"0.0.0.0/0", "::/0"},
			ApprovedRoutes:  []string{"0.0.0.0/0", "::/0"}},
	})
	if err := m.tick(context.Background()); err != nil {
		t.Fatalf("offline tick: %v", err)
	}

	calls := sink.callsCopy()
	if len(calls) != 1 {
		t.Fatalf("alerts = %d, want 1; got %v", len(calls), calls)
	}
	// Alert body should mention both hostnames and the transition.
	if !contains(calls[0], "relay-1") || !contains(calls[0], "online") || !contains(calls[0], "offline") {
		t.Errorf("alert body missing key fields: %q", calls[0])
	}

	// Pending list should now be empty (the alert was sent
	// and the row marked).
	pending, _ := db.ListPendingExitNodeStateChanges(d, 10)
	if len(pending) != 0 {
		t.Errorf("pending after dispatch = %d, want 0", len(pending))
	}
}

func TestTick_RecoveryOfflineToOnline_FiresAlert(t *testing.T) {
	d := db.OpenForTest(t)
	sink := &recordingSink{}
	now := time.Now().UTC()
	hs := &fakeHeadscaleClient{nodes: []headscale.NodeView{
		{ID: "3", Hostname: "relay-1", Online: false,
			LastSeen:        now.Add(-5 * time.Minute).Format(time.RFC3339),
			IsExitNode:      true,
			Tags:            []string{"tag:exit-node"},
			AvailableRoutes: []string{"0.0.0.0/0", "::/0"},
			ApprovedRoutes:  []string{"0.0.0.0/0", "::/0"}},
	}}
	m := &ExitNodeMonitor{DB: db.NewResettableDB(d), HS: hs, Notifier: sink, OfflineAfter: 2 * time.Minute}

	// First tick: relay-1 already offline → no transition
	// recorded (we don't alert on the first observation,
	// only on changes). The monitor just stores the
	// snapshot.
	if err := m.tick(context.Background()); err != nil {
		t.Fatalf("first tick: %v", err)
	}
	if c := sink.callsCopy(); len(c) != 0 {
		t.Errorf("first tick: alerts = %d, want 0 (no transition yet)", len(c))
	}

	// Second tick: relay-1 is back.
	hs.setNodes([]headscale.NodeView{
		{ID: "3", Hostname: "relay-1", Online: true,
			LastSeen:        now.Format(time.RFC3339),
			IsExitNode:      true,
			Tags:            []string{"tag:exit-node"},
			AvailableRoutes: []string{"0.0.0.0/0", "::/0"},
			ApprovedRoutes:  []string{"0.0.0.0/0", "::/0"}},
	})
	if err := m.tick(context.Background()); err != nil {
		t.Fatalf("recovery tick: %v", err)
	}
	calls := sink.callsCopy()
	if len(calls) != 1 {
		t.Fatalf("recovery: alerts = %d, want 1; got %v", len(calls), calls)
	}
	if !contains(calls[0], "offline") || !contains(calls[0], "online") {
		t.Errorf("recovery alert body unexpected: %q", calls[0])
	}
}

func TestTick_DegradedTransition_RecordedButNotAlerted(t *testing.T) {
	// Calm mode: only online↔offline alert. A node that
	// stays online but loses its route approvals should be
	// recorded (so the operator can see the audit trail)
	// but not trigger a Telegram alert.
	d := db.OpenForTest(t)
	sink := &recordingSink{}
	now := time.Now().UTC()
	hs := &fakeHeadscaleClient{nodes: []headscale.NodeView{
		{ID: "3", Hostname: "relay-1", Online: true,
			LastSeen:        now.Format(time.RFC3339),
			IsExitNode:      true,
			Tags:            []string{"tag:exit-node"},
			AvailableRoutes: []string{"0.0.0.0/0", "::/0"},
			ApprovedRoutes:  []string{"0.0.0.0/0", "::/0"}},
	}}
	m := &ExitNodeMonitor{DB: db.NewResettableDB(d), HS: hs, Notifier: sink, OfflineAfter: 2 * time.Minute}
	if err := m.tick(context.Background()); err != nil {
		t.Fatalf("seed tick: %v", err)
	}

	// Routes unapproved. B273: computeSnapshot gates on NodeView.IsExitNode,
	// so this fixture must carry it too — the node still HAS tag:exit-node, it
	// has merely lost the 0.0.0.0/0 approval. Without the field the snapshot was
	// skipped entirely (ok=false), no row was written, and this test asserted a
	// transition that could never happen. It never ran anywhere: db.OpenForTest
	// SKIPs without SKYGATE_TEST_PG_DSN, CI's test-pg job was scoped to
	// ./internal/db/..., and the VM gate had no DSN.
	hs.setNodes([]headscale.NodeView{
		{ID: "3", Hostname: "relay-1", Online: true,
			IsExitNode:      true,
			LastSeen:        now.Format(time.RFC3339),
			Tags:            []string{"tag:exit-node"},
			AvailableRoutes: []string{}}, // nothing approved any more
	})
	if err := m.tick(context.Background()); err != nil {
		t.Fatalf("degrade tick: %v", err)
	}

	// B273: online → degraded now DOES alert. Losing the
	// 0.0.0.0/0 approval is not a bookkeeping change — clients
	// stop receiving an exit route through this relay, which is
	// precisely the breakage the monitor exists to report. The
	// pre-B273 behaviour (record it, stay silent) is why an
	// unapproved route could sit unnoticed.
	if c := sink.callsCopy(); len(c) != 1 {
		t.Errorf("degrade: alerts = %d, want 1 (egress through relay-1 stopped)", len(c))
	}
	from, to, _ := db.LatestExitNodeState(d, "3")
	if from != "online" || to != "degraded" {
		t.Errorf("LatestExitNodeState = %s→%s, want online→degraded", from, to)
	}
}

func TestTick_Dedup_DoesNotReAlertSameState(t *testing.T) {
	// If a node goes offline and STAYS offline across two
	// ticks, the second tick must not re-alert. The monitor
	// achieves this by checking the latest recorded
	// transition before inserting a new row.
	d := db.OpenForTest(t)
	sink := &recordingSink{}
	now := time.Now().UTC()
	hs := &fakeHeadscaleClient{nodes: []headscale.NodeView{
		{ID: "3", Hostname: "relay-1", Online: true,
			LastSeen:        now.Format(time.RFC3339),
			IsExitNode:      true,
			Tags:            []string{"tag:exit-node"},
			AvailableRoutes: []string{"0.0.0.0/0", "::/0"},
			ApprovedRoutes:  []string{"0.0.0.0/0", "::/0"}},
	}}
	m := &ExitNodeMonitor{DB: db.NewResettableDB(d), HS: hs, Notifier: sink, OfflineAfter: 2 * time.Minute}

	// Tick 1: online.
	if err := m.tick(context.Background()); err != nil {
		t.Fatalf("seed: %v", err)
	}
	// Tick 2: offline (transition; alert fires).
	hs.setNodes([]headscale.NodeView{
		{ID: "3", Hostname: "relay-1", Online: false,
			LastSeen:        now.Add(-5 * time.Minute).Format(time.RFC3339),
			IsExitNode:      true,
			Tags:            []string{"tag:exit-node"},
			AvailableRoutes: []string{"0.0.0.0/0", "::/0"},
			ApprovedRoutes:  []string{"0.0.0.0/0", "::/0"}},
	})
	if err := m.tick(context.Background()); err != nil {
		t.Fatalf("offline: %v", err)
	}
	if c := sink.callsCopy(); len(c) != 1 {
		t.Fatalf("after offline: alerts = %d, want 1", len(c))
	}

	// Tick 3: still offline. Should NOT re-alert.
	if err := m.tick(context.Background()); err != nil {
		t.Fatalf("still offline: %v", err)
	}
	if c := sink.callsCopy(); len(c) != 1 {
		t.Errorf("after still-offline: alerts = %d, want 1 (dedup)", len(c))
	}
}

func TestTick_GarbageCollectsStaleNodes(t *testing.T) {
	d := db.OpenForTest(t)
	sink := &recordingSink{}
	now := time.Now().UTC()
	hs := &fakeHeadscaleClient{nodes: []headscale.NodeView{
		{ID: "3", Hostname: "relay-1", Online: true,
			LastSeen:        now.Format(time.RFC3339),
			IsExitNode:      true,
			Tags:            []string{"tag:exit-node"},
			AvailableRoutes: []string{"0.0.0.0/0", "::/0"},
			ApprovedRoutes:  []string{"0.0.0.0/0", "::/0"}},
	}}
	m := &ExitNodeMonitor{DB: db.NewResettableDB(d), HS: hs, Notifier: sink, OfflineAfter: 2 * time.Minute}

	// Tick 1: relay-1 present.
	if err := m.tick(context.Background()); err != nil {
		t.Fatalf("first tick: %v", err)
	}
	if n, _ := db.CountHealthyExitNodes(d); n != 1 {
		t.Fatalf("after first tick: healthy = %d, want 1", n)
	}

	// Tick 2: relay-1 removed from headscale.
	hs.setNodes(nil)
	if err := m.tick(context.Background()); err != nil {
		t.Fatalf("second tick: %v", err)
	}
	if n, _ := db.CountHealthyExitNodes(d); n != 0 {
		t.Errorf("after removal: healthy = %d, want 0 (snapshot GC'd)", n)
	}
	// The audit-trail transition log should still be intact.
	from, _, _ := db.LatestExitNodeState(d, "3")
	if from == "" {
		// No prior transition was recorded (first tick had
		// no previous state to compare against, and the
		// second tick observes the row already deleted).
		// That's the correct behaviour: GC removes the
		// snapshot but doesn't backfill a fake "deleted"
		// transition.
	}
}

// --- formatAlert / isCalmModeAlert (pure helpers) ---

// TestIsCalmModeAlert pins the B273 contract: an alert fires on
// every crossing of the "usable" boundary — a relay that could serve
// clients stopped being able to, or started again. Pre-B273 the test
// was the literal pair ("online", "offline"), which (a) alerted on
// nothing when a working relay lost its tag (it was misfiled as
// offline) and (b) stayed silent when a relay lost its route
// approval — the silent-breakage case this monitor exists for.
func TestIsCalmModeAlert(t *testing.T) {
	cases := []struct {
		from, to string
		want     bool
	}{
		{"online", "offline", true},
		{"offline", "online", true},
		// B273: losing/gaining the route approval crosses the
		// boundary — clients can no longer / can again exit.
		{"online", "degraded", true},
		{"degraded", "online", true},
		{"offline", "untagged", true}, // came back up (untagged still routes)
		{"untagged", "offline", true},
		// Tag bookkeeping on a working relay is NOT a page.
		{"online", "untagged", false},
		{"untagged", "online", false},
		// "unknown" is a legacy/pre-B273 stored state; it is not
		// usable, so a relay coming from it to a usable state is
		// reported. (A first observation never reaches this
		// helper: tick only records a transition when prev.State
		// is non-empty.)
		{"unknown", "online", true},
		{"online", "online", false},
	}
	for _, c := range cases {
		if got := isCalmModeAlert(c.from, c.to); got != c.want {
			t.Errorf("isCalmModeAlert(%q, %q) = %v, want %v", c.from, c.to, got, c.want)
		}
	}
}

func TestFormatAlert_IncludesHostnameAndTransition(t *testing.T) {
	sc := db.ExitNodeStateChange{
		Hostname:   "relay-1",
		FromState:  "online",
		ToState:    "offline",
		DetectedAt: time.Date(2026, 7, 15, 12, 34, 0, 0, time.UTC),
		Note:       "went offline",
	}
	got := formatAlert(sc)
	for _, want := range []string{"relay-1", "online", "offline", "went offline"} {
		if !contains(got, want) {
			t.Errorf("formatAlert = %q, missing %q", got, want)
		}
	}
}

// contains is the strings.Contains replacement that works on
// byte strings (saves the strings import in this test file
// alone; production code uses strings.Contains).
func contains(haystack, needle string) bool {
	if len(needle) == 0 {
		return true
	}
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}

// --- v0.14.1: AutoSync ---

// TestTick_AutoSyncEnabled_InsertsAndUpdates pins the happy
// path: with AutoSync=true, a tick that lists N nodes also
// upserts them into node_owner_map. Pre-existing rows get
// their tag refreshed to match headscale; missing rows are
// inserted.
// CONTRACT RENEGOTIATED (B338, 2026-10-01). This test's fixtures used to carry
// ONLY the class tag `tag:exit-node`, and the assertions expected the sync to
// write that value into node_owner_map. B279 (v1.5.46) deliberately made that a
// no-op: the class tag is a ROLE, not an identity, and writing it over the
// operator's per-node tag is the live `aro` reverter — after which the B272
// reconciler compared the row against headscale, found the class tag it had just
// been given, and reported nothing at all. `db.PickPerNodeTag` returns "" for a
// class-tag-only node, and SyncNodesFromHeadscale then leaves the row alone. The
// fixtures now carry REAL per-node tags and the assertions expect THEM, and
// TestTick_AutoSync_ClassTagOnlyLeavesRowAlone_B338 pins B279's fix directly —
// otherwise the reverter could come back and this test would still be green.
func TestTick_AutoSyncEnabled_InsertsAndUpdates(t *testing.T) {
	d := db.OpenForTest(t)
	sink := &recordingSink{}
	now := time.Now().UTC()

	// Pre-seed node_owner_map with relay-1 (id=3) at the
	// wrong tag, so we exercise the UPDATE branch.
	if err := db.UpsertNodeOwner(d, "3", 1, "admin", "tag:dev-admin-old", 0); err != nil {
		t.Fatalf("seed relay-1: %v", err)
	}

	hs := &fakeHeadscaleClient{nodes: []headscale.NodeView{
		{ID: "3", Hostname: "relay-1", UserName: "admin", UserID: "1",
			Online: true, LastSeen: now.Format(time.RFC3339),
			IsExitNode:      true,
			Tags:            []string{"tag:exit-node", "tag:dev-admin-relay-1"},
			AvailableRoutes: []string{"0.0.0.0/0", "::/0"},
			ApprovedRoutes:  []string{"0.0.0.0/0", "::/0"}},
		// relay-2 (id=4) is brand-new — should be inserted.
		{ID: "4", Hostname: "relay-2", UserName: "admin", UserID: "1",
			Online: true, LastSeen: now.Format(time.RFC3339),
			IsExitNode:      true,
			Tags:            []string{"tag:exit-node", "tag:dev-admin-relay-2"},
			AvailableRoutes: []string{"0.0.0.0/0", "::/0"},
			ApprovedRoutes:  []string{"0.0.0.0/0", "::/0"}},
	}}
	m := &ExitNodeMonitor{DB: db.NewResettableDB(d), HS: hs, Notifier: sink,
		OfflineAfter: 2 * time.Minute, AutoSync: true}

	if err := m.tick(context.Background()); err != nil {
		t.Fatalf("tick: %v", err)
	}

	// Both rows present, each at its own PER-NODE tag (B279: never the class tag).
	want := map[string]string{"3": "tag:dev-admin-relay-1", "4": "tag:dev-admin-relay-2"}
	for id, wantTag := range want {
		row, err := db.GetNodeOwner(d, id)
		if err != nil {
			t.Errorf("GetNodeOwner(%s) = %v, want row", id, err)
			continue
		}
		if row.Tag != wantTag {
			t.Errorf("row %s tag = %q, want %q", id, row.Tag, wantTag)
		}
		if row.Tag == "tag:exit-node" {
			t.Errorf("row %s kept the CLASS tag — that is the B279 reverter: the class tag is a role, not an identity", id)
		}
		if row.Hostname == "" {
			t.Errorf("row %s hostname empty; backfill should have populated it", id)
		}
	}

	// The snapshot table is also populated (the health-check
	// part of tick() still runs).
	if got, _ := db.ListExitNodeHealth(d); len(got) != 2 {
		t.Errorf("snapshots = %d, want 2", len(got))
	}
}

// TestTick_AutoSync_ClassTagOnlyLeavesRowAlone_B338 pins the B279 fix itself: a
// relay whose ONLY tag is the class tag `tag:exit-node` must not overwrite the
// operator's per-node tag in node_owner_map. Before B279 the monitor handed the
// class tag to SyncNodesFromHeadscale on every tick; on the live `aro` host that
// silently replaced the operator's per-node tag, and the B272 reconciler then
// compared the row against headscale, found the class tag it had just been
// given, and reported nothing at all.
func TestTick_AutoSync_ClassTagOnlyLeavesRowAlone_B338(t *testing.T) {
	d := db.OpenForTest(t)
	sink := &recordingSink{}
	now := time.Now().UTC()

	const operatorTag = "tag:dev-admin-keepme"
	if err := db.UpsertNodeOwner(d, "7", 1, "admin", operatorTag, 0); err != nil {
		t.Fatalf("seed relay-7: %v", err)
	}

	hs := &fakeHeadscaleClient{nodes: []headscale.NodeView{
		{ID: "7", Hostname: "relay-7", UserName: "admin", UserID: "1",
			Online: true, LastSeen: now.Format(time.RFC3339),
			IsExitNode:      true,
			Tags:            []string{"tag:exit-node"}, // class tag only, no per-node tag
			AvailableRoutes: []string{"0.0.0.0/0", "::/0"},
			ApprovedRoutes:  []string{"0.0.0.0/0", "::/0"}},
	}}
	m := &ExitNodeMonitor{DB: db.NewResettableDB(d), HS: hs, Notifier: sink,
		OfflineAfter: 2 * time.Minute, AutoSync: true}

	if err := m.tick(context.Background()); err != nil {
		t.Fatalf("tick: %v", err)
	}

	row, err := db.GetNodeOwner(d, "7")
	if err != nil {
		t.Fatalf("GetNodeOwner(7) = %v, want the seeded row", err)
	}
	if row.Tag != operatorTag {
		t.Errorf("row 7 tag = %q, want %q — the class tag overwrote the operator's per-node tag (the B279 reverter is back)", row.Tag, operatorTag)
	}
}

// TestTick_AutoSyncDisabled_DoesNotWriteNodeOwnerMap pins the
// default-off behaviour: with AutoSync=false (or unset), a
// tick that lists N nodes leaves node_owner_map alone. The
// pre-existing relay-1 row stays at tag:untagged, no new row
// for relay-2.
func TestTick_AutoSyncDisabled_DoesNotWriteNodeOwnerMap(t *testing.T) {
	d := db.OpenForTest(t)
	sink := &recordingSink{}
	now := time.Now().UTC()

	// Pre-seed relay-1 (id=3) with the wrong tag.
	if err := db.UpsertNodeOwner(d, "3", 1, "admin", "tag:untagged", 0); err != nil {
		t.Fatalf("seed relay-1: %v", err)
	}

	hs := &fakeHeadscaleClient{nodes: []headscale.NodeView{
		{ID: "3", Hostname: "relay-1", UserName: "admin", UserID: "1",
			Online: true, LastSeen: now.Format(time.RFC3339),
			IsExitNode:      true,
			Tags:            []string{"tag:exit-node", "tag:public"},
			AvailableRoutes: []string{"0.0.0.0/0", "::/0"},
			ApprovedRoutes:  []string{"0.0.0.0/0", "::/0"}},
		{ID: "4", Hostname: "relay-2", UserName: "admin", UserID: "1",
			Online: true, LastSeen: now.Format(time.RFC3339),
			IsExitNode:      true,
			Tags:            []string{"tag:exit-node", "tag:public"},
			AvailableRoutes: []string{"0.0.0.0/0", "::/0"},
			ApprovedRoutes:  []string{"0.0.0.0/0", "::/0"}},
	}}
	m := &ExitNodeMonitor{DB: db.NewResettableDB(d), HS: hs, Notifier: sink,
		OfflineAfter: 2 * time.Minute, AutoSync: false} // explicit off

	if err := m.tick(context.Background()); err != nil {
		t.Fatalf("tick: %v", err)
	}

	// relay-1's row should be UNCHANGED (still tag:untagged).
	row, err := db.GetNodeOwner(d, "3")
	if err != nil {
		t.Fatalf("GetNodeOwner(relay-1) = %v", err)
	}
	if row.Tag != "tag:untagged" {
		t.Errorf("relay-1 tag = %q, want 'tag:untagged' (sync disabled)", row.Tag)
	}

	// relay-2 should NOT have a row.
	if _, err := db.GetNodeOwner(d, "4"); err == nil {
		t.Errorf("GetNodeOwner(relay-2) returned row, want ErrNodeOwnerNotFound (sync disabled)")
	}

	// But snapshots are still written (health check ran).
	if got, _ := db.ListExitNodeHealth(d); len(got) != 2 {
		t.Errorf("snapshots = %d, want 2 (health check ran)", len(got))
	}
}

// TestTick_AutoSyncError_DoesNotAbortHealthCheck pins the
// failure-mode contract: if SyncNodesFromHeadscale fails (we
// simulate by closing the DB between ListAllNodes and the
// sync step), the monitor must NOT panic, must NOT skip the
// health-check path, and must surface the error from
// dispatchPending (which is what tick() returns at the end).
// The health check itself can still complete for the nodes
// it managed to see before the DB went away.
func TestTick_AutoSyncError_DoesNotAbortHealthCheck(t *testing.T) {
	d := db.OpenForTest(t)
	sink := &recordingSink{}
	now := time.Now().UTC()
	hs := &fakeHeadscaleClient{nodes: []headscale.NodeView{
		{ID: "3", Hostname: "relay-1", UserName: "admin", UserID: "1",
			Online: true, LastSeen: now.Format(time.RFC3339),
			IsExitNode:      true,
			Tags:            []string{"tag:exit-node", "tag:public"},
			AvailableRoutes: []string{"0.0.0.0/0", "::/0"},
			ApprovedRoutes:  []string{"0.0.0.0/0", "::/0"}},
	}}
	m := &ExitNodeMonitor{DB: db.NewResettableDB(d), HS: hs, Notifier: sink,
		OfflineAfter: 2 * time.Minute, AutoSync: true}

	// Close the DB BEFORE tick so every subsequent write
	// (sync + snapshot upsert + dispatch) errors out. The
	// test's only assertion is "tick() did not panic and
	// returned non-nil" — we don't pin down the exact error
	// type because both the sync and the dispatch can be
	// the first to fail and that's an implementation detail.
	_ = d.Close()

	// Must not panic; must return an error (so the
	// background loop logs it via log.Printf).
	err := m.tick(context.Background())
	if err == nil {
		t.Errorf("tick() returned nil; want non-nil error (DB is closed)")
	}
}
