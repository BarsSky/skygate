// Package monitoring — exit-node health monitor (v0.13.0, 2026-07-15).
//
// The monitor runs in a background goroutine and ticks every
// CheckEvery interval (default 5 min). Each tick:
//
//  1. Calls headscale.ListAllNodes to get the live view of every
//     node (online, last_seen, tags, available routes).
//
//  2. For each node, computes a state and updates the
//     exit_node_health snapshot (INSERT OR REPLACE).
//
//  3. Detects state transitions. In "calm" mode (the only mode
//     the user-facing alert path uses; verbose mode is internal
//     debug-only) we only alert on the two transitions that
//     matter: online→offline and offline→online.
//
//  4. Dispatches pending alerts (rows in
//     exit_node_state_changes with alerted_at = 0) via the
//     Notifier sink.
//
// The monitor is the long-lived goroutine the operator
// interacts with via /admin/exit-nodes (the "Run health check
// now" button calls CheckNow) and the bot (the /exit_nodes_health
// command reads the same DB rows the monitor writes).
//
// Concurrency: the monitor's tick() is the only writer to
// exit_node_health / exit_node_state_changes outside of the
// /admin/exit-nodes handler. Both paths are SQLite-serialised
// by the database/sql connection pool, so a concurrent tick +
// admin click is safe — the second writer just overwrites the
// first (the snapshot is "most recent view wins" by design).
//
// The CheckNow method uses a sync.Mutex to serialise concurrent
// manual triggers (e.g. an admin clicking twice in quick
// succession) — without it, two parallel ticks could insert
// duplicate transition rows. The mutex only protects
// CheckNow → tick(); the background ticker runs single-threaded
// by construction.
package monitoring

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	"skygate/internal/db"
	"skygate/internal/headscale"
	"skygate/internal/localtime"
)

// NotifierSink is the subset of telegram.Notifier the monitor
// needs. Defined here as an interface so tests can wire a
// no-op or a recording fake without importing internal/telegram
// (which would create a cycle through internal/handlers →
// internal/telegram → ...).
type NotifierSink interface {
	SendAlert(text string) int64
}

// noopSink is the fallback when the operator hasn't configured
// a Telegram bot yet. SendAlert returns 0 (no alert id) which
// the dispatch loop treats as "alert was queued" for the
// purposes of marking the row alerted — we don't want a
// missing Telegram bot to leave the dispatch table growing
// forever.
type noopSink struct{}

// SendAlert is the no-op implementation of NotifierSink. Returns
// 0 to match the production telegram.NoopNotifier contract.
func (noopSink) SendAlert(string) int64 { return 0 }

// HeadscaleClient is the subset of *headscale.Client the
// monitor uses. Pulled out as an interface so tests can pass a
// fake that returns canned node lists without involving the
// real headscale HTTP API.
type HeadscaleClient interface {
	ListAllNodes() ([]headscale.NodeView, error)
}

// ExitNodeMonitor is the long-lived background monitor. One
// instance per process. Start() launches the goroutine; the
// caller passes a context it can cancel to stop the loop
// cleanly on shutdown.
type ExitNodeMonitor struct {
	// DB is the live pool source (B208 pattern, used by
	// admin.Service). The ResettableDB wrapper from
	// internal/db (B203) is the canonical implementation —
	// it transparently follows the B203 hot-reload. The
	// tests use db.NewResettableDB(plain *sql.DB) to
	// satisfy the DBSource interface. Pre-B224 this was
	// a captured *sql.DB; the first B203 pool swap closed
	// the captured pool and every tick thereafter got
	// "sql: database is closed" (the captured pointer is
	// stale). B224 migrated to DBSource + .Current() per
	// call so the monitor transparently follows the swap.
	DB         db.DBSource
	HS         HeadscaleClient
	Notifier   NotifierSink
	CheckEvery time.Duration
	// OfflineAfter (v0.32.16 — semantics changed) is the time
	// window for the FORGIVING fallback only. It is no longer
	// a "stale last_seen → mark offline" threshold.
	//
	// Old (buggy) logic: headscale says online + last_seen
	// older than OfflineAfter → mark offline. This produced
	// false-negatives for idle exit-nodes (no peer activity
	// in 2 min) which headscale still considers online.
	//
	// New logic: headscale says online → trust it (always).
	// The OfflineAfter window is only consulted when headscale
	// says OFFLINE: if we just saw the node within OfflineAfter
	// we still call it online (catches transient headscale
	// booleans that flip false while the node is still
	// reachable). Outside the window + offline → mark offline.
	//
	// Zero value = 2 min (sane default; can be overridden via
	// SKYGATE_EXIT_NODE_OFFLINE_AFTER).
	OfflineAfter time.Duration

	// OnStartup runs an immediate check at Start() time, so a
	// fresh skygate that starts when all exit-nodes are down
	// sends the "0 healthy" alert on the first tick instead of
	// waiting up to CheckEvery. Default true.
	OnStartup bool

	// AutoSync (v0.14.1) — when true, the tick path also
	// calls db.SyncNodesFromHeadscale before classifying
	// nodes, so /admin/exit-nodes and the bot's /exit_nodes
	// always see the latest headscale→portal mapping. The
	// cost is one SELECT + one INSERT-or-UPDATE per node
	// per tick; off by default so operators with large
	// tailnets can opt in deliberately. On a single-tailnet
	// deployment (the typical Skygate install) the cost is
	// negligible and the value (no orphan exit-nodes in
	// the UI) is worth turning it on.
	AutoSync bool

	mu sync.Mutex // serialises CheckNow → tick(); the goroutine itself is single-threaded
}

// Start launches the background loop. Returns immediately;
// cancel ctx to stop. The first scheduled tick fires after
// CheckEvery (so a fresh start doesn't spam admins with
// "what's the state right now" on every restart unless
// OnStartup is true, in which case the immediate pre-tick
// fires before the loop starts).
func (m *ExitNodeMonitor) Start(ctx context.Context) {
	if m.CheckEvery == 0 {
		m.CheckEvery = 5 * time.Minute
	}
	if m.OfflineAfter == 0 {
		m.OfflineAfter = 2 * time.Minute
	}
	if m.Notifier == nil {
		m.Notifier = noopSink{}
	}

	// Immediate pre-tick: if the operator's tailnet has no
	// healthy exit-nodes at boot, they need to know NOW, not
	// in 5 minutes. The pre-tick re-uses the same path as the
	// background tick so any state-change it observes is
	// handled by the same dedup / alert pipeline.
	if m.OnStartup {
		if err := m.tick(ctx); err != nil {
			log.Printf("exit-node-monitor: startup tick failed: %v", err)
		}
	}

	go func() {
		t := time.NewTicker(m.CheckEvery)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if err := m.tick(ctx); err != nil {
					log.Printf("exit-node-monitor: tick failed: %v", err)
				}
			}
		}
	}()
}

// CheckNow runs one tick immediately. Used by the
// "Run health check now" button on /admin/exit-nodes so the
// operator doesn't have to wait up to CheckEvery for a
// manual refresh. The mutex serialises concurrent CheckNow
// calls; the background tick is unaffected.
func (m *ExitNodeMonitor) CheckNow(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.tick(ctx)
}

// tick is one pass of the monitor. Public for testability —
// tests call tick() directly with a fake HeadscaleClient and
// an in-memory DB. The same method is used by both the
// background ticker and CheckNow().
func (m *ExitNodeMonitor) tick(ctx context.Context) error {
	if m.DB == nil {
		return fmt.Errorf("monitor: DB is nil")
	}
	if m.HS == nil {
		return fmt.Errorf("monitor: HS is nil")
	}
	if m.OfflineAfter == 0 {
		m.OfflineAfter = 2 * time.Minute
	}

	// 1. Pull the live view from headscale.
	nodes, err := m.HS.ListAllNodes()
	if err != nil {
		// ListAllNodes has its own cache + retry; an error
		// here means headscale is unreachable. We don't
		// touch the snapshot table (a transient headscale
		// blip shouldn't mark every node offline), but we
		// do dispatch any pending alerts we already know
		// about so the operator hears about old transitions
		// even when the API is flaky.
		log.Printf("exit-node-monitor: ListAllNodes failed: %v", err)
		return m.dispatchPending(ctx)
	}

	now := time.Now().UTC()

	// 1.5. Auto-heal node_owner_map (v0.14.1). When the
	// operator enables AutoSync, every tick upserts the
	// headscale→portal mapping for the nodes we just
	// listed, so /admin/exit-nodes and the bot's /exit_nodes
	// always see the latest view without an admin button
	// click. A failure here is logged but does NOT abort
	// the health-check path — the snapshot update is the
	// monitor's main job, and a transient sync failure
	// (e.g. SQLITE_BUSY on a write-locked row) shouldn't
	// suppress an exit-node alert.
	if m.AutoSync {
		infos := make([]db.SyncNodeInfo, 0, len(nodes))
		for _, n := range nodes {
			// B279 (v1.5.46): never `n.Tags[0]`.
			//
			// This loop is the live `aro` reverter: a relay carrying
			// only the class tag `tag:exit-node` handed that value to
			// SyncNodesFromHeadscale on every tick, which overwrote the
			// operator's per-node tag in node_owner_map — after which
			// the B272 reconciler compared the row against headscale,
			// found the class tag it had just been given, and reported
			// nothing at all. PickPerNodeTag returns "" when the node
			// has no per-node tag, which makes the sync leave the row
			// alone (see SyncNodesFromHeadscale's class-tag branch).
			hsUID, _ := strconv.ParseInt(n.UserID, 10, 64)
			infos = append(infos, db.SyncNodeInfo{
				ID:       n.ID,
				Hostname: n.Hostname,
				Tag:      db.PickPerNodeTag(n.Tags),
				Username: n.UserName,
				HSUserID: hsUID,
				TaggedBy: 0, // system sync (the admin /sync_nodes path also uses 0)
			})
		}
		ins, upd, serr := db.SyncNodesFromHeadscale(m.DB.Current(), infos)
		if serr != nil {
			log.Printf("exit-node-monitor: auto-sync failed: %v", serr)
		} else {
			// Always log, not just on changes: silent
			// ticks make it hard to confirm the feature is
			// working. A typical tick is "0 inserted, 0
			// updated" — the operator wants to see that
			// line every CheckEvery.
			log.Printf("exit-node-monitor: auto-sync inserted=%d updated=%d", ins, upd)
		}
	}

	// 2 + 3. Update snapshots and detect transitions.
	//
	// B273 (v1.5.18): only nodes that ARE exit nodes by the shared
	// predicate (headscale.NodeView.IsExitNode — tag:exit-node OR an
	// `exit-*`/`exitnode*` name OR an advertised 0.0.0.0/0|::/0 base)
	// get a snapshot row. Pre-B273 the monitor wrote a row for EVERY
	// node in the tailnet, so a 14-node tailnet produced 11 permanent
	// `state=offline` rows describing plain laptops — noise that made
	// the snapshot table useless for triage and made the bot's
	// /exit_nodes_health list every device in the tailnet. A node that
	// stops being an exit node (untagged AND no longer advertising the
	// base routes) has its row removed here, which also removes it from
	// the 0-healthy banner's denominator.
	// B538 (2026-11-28): refresh each skygate-registered relay's IPv6 verdict BEFORE
	// the snapshot pass, so the ladder can tell "healthy" from "promises IPv6 it
	// cannot deliver". The probes are bounded (ssh ConnectTimeout=10) and only touch
	// relays headscale reports online.
	uplinkByHost := m.refreshUplinkVerdicts(nodes)
	liveIDs := make(map[string]struct{}, len(nodes))
	for _, n := range nodes {
		liveIDs[n.ID] = struct{}{}
		if !n.IsExitNode {
			if _, err := db.GetExitNodeHealth(m.DB.Current(), n.ID); err == nil {
				if derr := db.DeleteExitNodeHealth(m.DB.Current(), n.ID); derr != nil {
					log.Printf("exit-node-monitor: prune non-exit node %s: %v", n.ID, derr)
				}
			}
			continue
		}
		snapshot, isExit := m.computeSnapshot(n, now, uplinkByHost[strings.ToLower(strings.TrimSpace(n.Hostname))])
		if !isExit {
			continue
		}
		prev, _ := db.GetExitNodeHealth(m.DB.Current(), n.ID)
		if err := db.UpsertExitNodeHealth(m.DB.Current(), snapshot); err != nil {
			log.Printf("exit-node-monitor: upsert %s: %v", n.ID, err)
			continue
		}
		// Transition: any change to a stored state other than
		// (last_state, last_state_change_at) counts. The alert
		// dispatch fires for every crossing of the "usable"
		// boundary (see isCalmModeAlert); tag-only changes
		// (online ↔ untagged) are recorded in the log but stay
		// quiet.
		if prev.State != "" && prev.State != snapshot.State {
			_, lastTo, _ := db.LatestExitNodeState(m.DB.Current(), n.ID)
			// Dedup: if the latest recorded transition has
			// the same to_state, the alert for that
			// transition has already been queued (or the
			// operator has seen it). Skip the insert.
			//
			// The 5-second window here is a defensive
			// guard: if a transition happens twice within
			// 5s (e.g. a single-tick online→offline→online
			// blip), the second observation would otherwise
			// insert a row and re-alert. The LatestExitNode
			// check catches this.
			if lastTo == snapshot.State {
				continue
			}
			note := m.transitionNote(prev, snapshot)
			if _, err := db.RecordExitNodeStateChange(m.DB.Current(), db.ExitNodeStateChange{
				NodeID:     n.ID,
				Hostname:   snapshot.Hostname,
				FromState:  prev.State,
				ToState:    snapshot.State,
				DetectedAt: now,
				Note:       note,
			}); err != nil {
				log.Printf("exit-node-monitor: record state change for %s: %v", n.ID, err)
			}
		}
	}

	// 4. Garbage-collect snapshots for nodes that no longer
	// exist in headscale. Without this, an admin who deletes
	// a node in the headscale UI would see it stuck "offline"
	// on /admin/exit-nodes forever.
	//
	// We don't delete the transition log; that's a permanent
	// audit trail.
	snapshots, err := db.ListExitNodeHealth(m.DB.Current())
	if err == nil {
		for _, s := range snapshots {
			if _, ok := liveIDs[s.NodeID]; !ok {
				if err := db.DeleteExitNodeHealth(m.DB.Current(), s.NodeID); err != nil {
					log.Printf("exit-node-monitor: delete stale %s: %v", s.NodeID, err)
				}
			}
		}
	}

	// 5. Dispatch pending alerts.
	return m.dispatchPending(ctx)
}

// computeSnapshot turns one headscale node into an
// ExitNodeHealth row. The rules:
//
//	online: headscale.Online is true AND (last_seen is empty
//	        OR last_seen is within OfflineAfter).
//
//	advertised_routes_ok: the node's AvailableRoutes include
//	        both 0.0.0.0/0 and ::/0 (the two CIDRs a relay
//	        must advertise to be a useful internet exit). The
//	        check is the same one scripts/check_exit_nodes.py
//	        uses for the deploy-time test, so a node that's
//	        "online" but missing either CIDR lands in the
//	        degraded bucket. Informational only — see the
//	        state ladder below for what drives health.
//
//	has_exit_tag: tag:exit-node is present in n.Tags.
//
//	state: the discrete outcome.
//
//	  online    — online AND the 0.0.0.0/0 base route is
//	              APPROVED AND the node carries tag:exit-node.
//	              Nothing for the operator to do.
//	  untagged  — online AND the base route is approved, but
//	              the node has no tag:exit-node. The relay
//	              WORKS (headscale routes client traffic
//	              through it; it is the state every
//	              `--advertise-exit-node` relay starts in), so
//	              it stays healthy — but the missing tag
//	              breaks every tag-anchored feature (ACL
//	              `via` pins, pre-auth keys minted with
//	              tag:exit-node, the /admin/exit-nodes "Tag as
//	              exit-node" affordance), so it is surfaced as
//	              its own state instead of silently passing.
//	  degraded  — online, but the node is not a usable exit:
//	              the 0.0.0.0/0 base route is not approved (or
//	              not advertised) yet. This is the "admin ran
//	              --advertise-routes but forgot to approve it"
//	              case, and ALSO the case that used to be
//	              reported as `online` (healthy) because the
//	              pre-B273 check looked at AvailableRoutes
//	              (advertised) instead of ApprovedRoutes.
//	  offline   — headscale says the node is not online.
//	  (not_exit_node) — returned as ok=false; the caller
//	              skips the node entirely and prunes any stale
//	              row. Pre-B273 this state was spelled
//	              "offline", which is what produced the
//	              "Нет рабочих exit-узлов!" banner on a
//	              tailnet whose only relay was an untagged but
//	              perfectly working exit node (live: the
//	              native host `aro`, node `exit-node-vps`).
//
//	healthy: a coarse boolean the /admin/exit-nodes page
//	        renders as a green/red dot and counts into
//	        "N/M здоровых". True iff state is "online" or
//	        "untagged" — i.e. "can a device actually route
//	        internet through this node right now?".
//
// B273 (v1.5.18): the "is this an exit node?" question is
// answered by headscale.NodeView.IsExitNode — the SAME
// predicate ListExitNodes uses to build /my/exit-nodes — so the
// admin page and the user page can no longer disagree about
// whether a node is an exit node at all.
func (m *ExitNodeMonitor) computeSnapshot(n headscale.NodeView, now time.Time, uplink headscale.UplinkVerdict) (db.ExitNodeHealth, bool) {
	if !n.IsExitNode {
		return db.ExitNodeHealth{}, false
	}
	hasTag := false
	for _, t := range n.Tags {
		// EqualFold: headscale stores the operator's spelling,
		// and a `Tag:Exit-Node` typo must not read as "untagged"
		// while the same string matches everywhere else
		// (headscale.hasExitNodeTag uses EqualFold too).
		if strings.EqualFold(t, "tag:exit-node") {
			hasTag = true
			break
		}
	}
	hasV4, hasV6 := false, false
	for _, r := range n.AvailableRoutes {
		if r == "0.0.0.0/0" {
			hasV4 = true
		}
		if r == "::/0" {
			hasV6 = true
		}
	}
	routesOK := hasV4 && hasV6
	// approvedV4 is the operational signal: headscale only hands a
	// client the 0.0.0.0/0 exit route when the route row is approved.
	// Advertised-but-unapproved is exactly the state the old code
	// called healthy.
	approvedV4 := false
	for _, r := range n.ApprovedRoutes {
		if r == "0.0.0.0/0" {
			approvedV4 = true
			break
		}
	}

	// Online detection (v0.32.16 — fixed): trust headscale's
	// `n.Online` field as the primary signal. The previous
	// version of this code OVERRODE n.Online=true to false
	// whenever last_seen was older than OfflineAfter, which
	// produced false-negatives for idle exit-nodes (no peer
	// traffic in the last 2 min) — headscale's boolean still
	// said online=true, but the monitor marked them offline.
	//
	// The right semantic:
	//   - headscale says online → trust it (idle nodes are
	//     healthy nodes without peer activity)
	//   - headscale says offline + last_seen recent (within
	//     OfflineAfter) → forgiving fallback: mark online
	//     (catches transient headscale-side blips where the
	//     boolean flipped to false but we just saw the node)
	//   - headscale says offline + last_seen old → mark offline
	//
	// headscale's LastSeen is RFC3339Nano. time.Parse handles
	// both. We don't fail the snapshot on a parse error —
	// fall through to the boolean fallback (which may itself
	// be wrong, but it's the best we can do).
	online := n.Online
	if !online && n.LastSeen != "" {
		var t time.Time
		var perr error
		if t, perr = time.Parse(time.RFC3339Nano, n.LastSeen); perr != nil {
			t, perr = time.Parse(time.RFC3339, n.LastSeen)
		}
		if perr == nil && now.Sub(t) <= m.OfflineAfter {
			online = true
		}
	}

	// State machine (B273). The ladder is ordered by
	// "what stops a client from routing through this node?":
	//
	//   1. the node is not reachable at all        → offline
	//   2. it cannot serve the default route       → degraded
	//   3. it serves it but has no exit-node tag   → untagged (works)
	//   4. everything is in place                  → online
	//
	// The pre-B273 ladder put `!hasTag` into the offline bucket
	// (case !online || !hasTag → "offline"), which reported a
	// working untagged relay as "не работает".
	// B538 (2026-11-28): ADVERTISING ::/0 WITHOUT AN IPv6 UPLINK IS NOT HEALTHY.
	//
	// The relay looks perfect from headscale's side — online, ::/0 advertised and
	// approved — and that is exactly the trap: the route is a promise the host cannot
	// keep. Clients send their IPv6 into the tunnel and it dies there (live: `aisha`,
	// `Ip6OutNoRoutes` 36 627; a 5G phone lost Instagram while every v4 app worked,
	// because Meta is v6-first and does not fall back quickly).
	//
	// The verdict comes from the monitor's own probe (see refreshUplinkVerdicts), and
	// only a POSITIVE "no" is treated as degraded: unknown must not accuse a relay.
	advertisesV6Base := false
	for _, r := range n.AvailableRoutes {
		if strings.TrimSpace(r) == headscale.ExitV6BaseRoute {
			advertisesV6Base = true
			break
		}
	}
	v6BlackHole := advertisesV6Base && uplink == headscale.UplinkNo

	// B545 (2026-12-01): ADVERTISING ::/0 THAT HEADSCALE NEVER APPROVED IS THE SAME
	// PROMISE WITHOUT THE DELIVERY. headscale hands a client a route only when it is
	// approved, so a relay that advertises ::/0 and is not approved routes NOBODY's
	// IPv6 — while every page said "online". Live: the only relay with an approved
	// ::/0 was the one with no global IPv6 at all (its probe answered noaddr, but its
	// ::/0 was approved), and the three relays that really forward v6 were the ones
	// whose ::/0 nobody had approved. Both halves are this block's subject.
	approvedV6Base := false
	for _, r := range n.ApprovedRoutes {
		if strings.TrimSpace(r) == headscale.ExitV6BaseRoute {
			approvedV6Base = true
			break
		}
	}
	v6Unapproved := advertisesV6Base && !approvedV6Base

	var state string
	switch {
	case !online:
		state = "offline"
	case !approvedV4:
		state = "degraded"
	case v6BlackHole:
		// Same bucket as an unapproved default: from a client's point of view the
		// relay is unusable for the family it promised. The page names the reason
		// (B538 banner) so this does not read as "the relay is down".
		state = "degraded"
	case v6Unapproved:
		// The host may be perfectly capable — the page names the fix (approve ::/0)
		// — but until somebody approves it, no client receives the v6 default through
		// this relay, which is exactly what a v6-first app (Instagram on 4G) notices.
		state = "degraded"
	case !hasTag:
		state = "untagged"
	default:
		state = "online"
	}
	healthy := exitNodeUsable(state)

	return db.ExitNodeHealth{
		NodeID:              n.ID,
		Hostname:            n.Hostname,
		Online:              online,
		LastSeen:            n.LastSeen,
		AdvertisedRoutesOK:  routesOK,
		HasExitTag:          hasTag,
		State:               state,
		Healthy:             healthy,
		LastCheckAt:         now,
		LastStateChangeAt:   now, // updated only on actual transitions below
		ConsecutiveFailures: 0,   // reserved for a future "headscale unreachable" counter
	}, true
}

// exitNodeUsable answers the only question the health columns
// and the "N/M здоровых" counter actually ask: can a device
// route internet through this node right now?
//
//	online   — yes, fully configured.
//	untagged — yes: headscale routes through it (the 0.0.0.0/0
//	           route is approved), the only gap is the
//	           tag:exit-node bookkeeping, which does not affect
//	           data-plane routing. Reported as healthy but
//	           flagged, so the operator sees the gap without
//	           being told the relay is broken (live case: the
//	           `aro` host, where the only relay is untagged and
//	           the admin page claimed "Нет рабочих exit-узлов!"
//	           while /my/exit-nodes correctly showed "online").
//	degraded — no: the default route is not approved, so
//	           clients get no exit route even though the node
//	           is up.
//	offline  — no.
//
// Kept as a helper because both the snapshot's Healthy flag and
// the alert dedup (see isCalmModeAlert) must agree on it.
func exitNodeUsable(state string) bool {
	switch state {
	case "online", "untagged":
		return true
	}
	return false
}

// ExitNodeUsable is the EXPORTED form of exitNodeUsable for callers outside this
// package (B356, 2026-10-07).
//
// Why an export instead of a copy: the property it answers — "can a device route
// internet through this relay right now?" — is the one the ACL generator needs in
// order to decide whether a `via=` pin may name a relay at all. B273 made this the
// single source of truth for `Healthy` and for the alert boundary; an ACL-side
// re-derivation (`state == "online"`) would be the second predicate B273 exists to
// prevent, and it would drift the day a new usable state is added. Delegating keeps
// `exitNodeUsable` itself (and the B273 contracts that grep for it) untouched.
func ExitNodeUsable(state string) bool { return exitNodeUsable(state) }

// transitionNote returns a human-readable annotation for the
// transition log row. Today the note is just the reason
// (last_seen, routes, or tag); future changes (e.g. latency
// spikes) can extend the format without breaking the schema.
func (m *ExitNodeMonitor) transitionNote(prev, next db.ExitNodeHealth) string {
	if prev.Online != next.Online {
		if next.Online {
			return "came back online"
		}
		return "went offline"
	}
	if prev.AdvertisedRoutesOK != next.AdvertisedRoutesOK {
		if next.AdvertisedRoutesOK {
			return "routes now approved"
		}
		return "routes unapproved"
	}
	if prev.HasExitTag != next.HasExitTag {
		if next.HasExitTag {
			return "tag:exit-node added"
		}
		return "tag:exit-node removed"
	}
	return ""
}

// dispatchPending fires a Telegram alert for every row in
// exit_node_state_changes where alerted_at = 0. After each
// successful send the row is marked alerted so the next tick
// doesn't re-send.
//
// Calm-mode behaviour: only the online→offline and
// offline→online transitions are alerted. degraded/unknown
// transitions are still recorded in the log (for the operator's
// audit trail) but the alert is suppressed here. The "is this
// a calm-mode transition?" check is the pair (online, offline)
// — the only two states that matter for "is the tailnet
// actually able to exit the internet right now?".
func (m *ExitNodeMonitor) dispatchPending(ctx context.Context) error {
	pending, err := db.ListPendingExitNodeStateChanges(m.DB.Current(), 32)
	if err != nil {
		return fmt.Errorf("list pending: %w", err)
	}
	if len(pending) == 0 {
		return nil
	}
	for _, sc := range pending {
		if !isCalmModeAlert(sc.FromState, sc.ToState) {
			// Mark alerted anyway so the loop doesn't
			// re-examine the row on every tick. The note
			// column still records what happened; only the
			// Telegram send is suppressed.
			_ = db.MarkExitNodeStateChangeAlerted(m.DB.Current(), sc.ID)
			continue
		}
		msg := formatAlert(sc)
		m.Notifier.SendAlert(msg)
		if err := db.MarkExitNodeStateChangeAlerted(m.DB.Current(), sc.ID); err != nil {
			log.Printf("exit-node-monitor: mark alerted %d: %v", sc.ID, err)
		}
	}
	return nil
}

// isCalmModeAlert returns true iff the transition crosses the
// usable boundary in either direction: a relay that could serve
// clients stopped being able to (or started again). That is the
// only question worth a Telegram alert — it is the operator's
// "did internet egress just break / come back?" signal.
//
// B273 (v1.5.18): the test is exitNodeUsable on both sides, not
// the literal pair ("online", "offline"). Pre-B273:
//   - offline → untagged  (a working-but-untagged relay coming
//     back up) was NOT alerted, because the target state was
//     spelled "offline" back then; now that untagged is its own
//     usable state, the "came back" alert fires as it should;
//   - online → degraded  (the default route lost its approval)
//     was NOT alerted at all — the exact silent breakage this
//     monitor exists to catch.
//
// `untagged` ↔ `online` (a tag being added or removed on a
// relay that keeps working) does not cross the boundary and
// stays quiet, so tagging a working relay does not page anyone.
func isCalmModeAlert(from, to string) bool {
	return exitNodeUsable(from) != exitNodeUsable(to)
}

// formatAlert renders one transition as the Telegram message
// body. The format is operator-friendly: hostname, transition,
// note, when it happened. Kept compact because Telegram Bot
// API messages cap at 4096 chars and a row from a single
// transition is well under that.
func formatAlert(sc db.ExitNodeStateChange) string {
	ts := localtime.Format(sc.DetectedAt)
	if sc.Note != "" {
		return fmt.Sprintf("🛰️ exit-node %s: %s → %s (%s, %s)", sc.Hostname, sc.FromState, sc.ToState, sc.Note, ts)
	}
	return fmt.Sprintf("🛰️ exit-node %s: %s → %s (%s)", sc.Hostname, sc.FromState, sc.ToState, ts)
}

// probeRelayUplinkEvidenceFn is headscale.ProbeIPv6Evidence, injectable so the monitor's
// tests never dial a VPS (the same pattern the route ladder uses for its runner).
//
// B544: the monitor keeps the EVIDENCE, not just the verdict — «no» without the missing
// piece is a shrug, while «no (reason nonat66)» is a fix.
var probeRelayUplinkEvidenceFn = headscale.ProbeIPv6Evidence

// probeMTUFn is headscale.ProbeMTU (B547), injectable for the same reason: the tests must
// not dial a VPS, and the path-MTU facts are a separate measurement from the v6 verdict.
var probeMTUFn = headscale.ProbeMTU

// The evidence key is shared with the page (headscale.UplinkEvidenceKey): global_settings
// rather than a new column — the value is diagnostic text, it needs no index, and a
// migration for a log line would cost more than it carries.

// refreshUplinkVerdicts asks every ONLINE skygate-registered relay whether it can
// actually route IPv6, stores the tri-state verdict in exit_servers.ipv6_uplink and
// returns it keyed by lower-cased hostname for the snapshot pass (B538).
//
// WHY HERE AND NOT ON THE PAGE. /admin/exit-nodes renders on demand; ssh-ing to four
// relays in four countries while the operator waits would make the page's latency a
// function of VPS health. The monitor already walks the same rows on a timer, so it
// owns the probe and the page reads a column.
//
// WHAT THIS FUNCTION MUST NOT DO: turn "I could not ask" into "no". An offline relay
// is skipped (its stored verdict stands — it is not evidence about the host), and a
// failed probe keeps the previous verdict instead of wiping it. Only a definitive
// `UplinkNo` from the host may withhold `::/0`.
func (m *ExitNodeMonitor) refreshUplinkVerdicts(nodes []headscale.NodeView) map[string]headscale.UplinkVerdict {
	out := make(map[string]headscale.UplinkVerdict, len(nodes))
	rows, err := db.ListExitServers(m.DB.Current())
	if err != nil {
		log.Printf("exit-node-monitor: B538 uplink: ListExitServers: %v", err)
		return out
	}
	if len(rows) == 0 {
		return out
	}
	online := make(map[string]bool, len(nodes))
	for _, n := range nodes {
		if n.Online {
			online[strings.ToLower(strings.TrimSpace(n.Hostname))] = true
		}
	}
	for _, r := range rows {
		key := strings.ToLower(strings.TrimSpace(r.Hostname))
		// B546: the column and the verdict are two DIFFERENT tri-states. Reading the int
		// straight into the headscale type (the pre-B546 code) shifted the scale by one:
		// db 1 = yes read as headscale no. The translation is the only place they meet.
		stored := relayUplinkFromDB(r.IPv6Uplink)
		if !online[key] {
			out[key] = stored
			continue
		}
		// B546: the PREVIOUS sample is the last completed probe's evidence line (already
		// stored for the page). It is read BEFORE this tick overwrites it, and it is what
		// turns a single NO into a sample rather than a measurement.
		prevDetail, _ := db.GetGlobalSetting(m.DB.Current(), headscale.UplinkEvidenceKey(r.Hostname), "")
		// B548: the WINDOW is the measurement. B546's «two NOs in a row» still sampled a
		// bursty uplink at random; three consecutive NOs (15 min) are needed to call a relay
		// degraded, and one YES inside the last hour restores it. The window survives a
		// restart and is readable, because «why is this row online with dial=0 in the
		// evidence» has to have an answer.
		history, _ := db.GetGlobalSetting(m.DB.Current(), V6SamplesKey(r.Hostname), "")
		sshInfo, serr := db.LookupExitServerSSH(m.DB.Current(), r.Hostname)
		if serr != nil {
			out[key] = stored
			continue
		}
		ev, perr := probeRelayUplinkEvidenceFn(r.Hostname, sshInfo.Target, sshInfo.KeyPath)
		sample := ev.Verdict
		if perr != nil {
			// Unreadable ≠ "no". Keep what we knew; only a relay we never learned
			// anything about stays Unknown (which never accuses it).
			sample = headscale.UplinkUnknown
			if stored == headscale.UplinkUnknown {
				log.Printf("exit-node-monitor: B538 uplink probe for %s failed (%v) — verdict stays unknown (::/0 is not withdrawn on a guess)", r.Hostname, perr)
			}
		}
		// B544: keep the evidence (which piece answered what) so /admin/exit-nodes can
		// name the missing link without ssh-ing on every render.
		if perr == nil {
			if ev.Detail != "" {
				if serr := db.SetGlobalSetting(m.DB.Current(), headscale.UplinkEvidenceKey(r.Hostname), ev.Detail); serr != nil {
					log.Printf("exit-node-monitor: B544 store v6 evidence for %s: %v", r.Hostname, serr)
				}
			}
			// B548: the relay's OWN https egress is not the client path. When the TCP connect
			// succeeds but the handshake never completes (emilia: path MTU 1456 < interface
			// 1500, no PMTU probing), clients still get through — their packets enter the
			// tunnel at 1280 — so this is logged ONCE per transition as an explanation, never
			// as a degrade. The verdict and the ladder do not read `tls`.
			if tls, measured := ev.Pieces[headscale.PathTLS]; measured && tls == 0 && ev.Pieces[headscale.PathDial] == 1 {
				prevTLS, hadPrev := headscale.ParseUplinkEvidence(prevDetail).Pieces[headscale.PathTLS]
				if !hadPrev || prevTLS != 0 {
					log.Printf("exit-node-monitor: B548 %s reaches the v6 internet (dial ok) but its OWN https handshake does not complete — that is the relay's egress, not the client path; verdict stays %s", r.Hostname, ev.Describe())
				}
			}
			// B547: the PATH MTU is a fact of its own — a relay can have a working v6 address
			// and route while every packet above the path MTU disappears (emilia: 1456 vs
			// 1500, probing off). Measured over the same transport, stored under its own key,
			// and deliberately NOT part of the state ladder: it explains a flapping verdict,
			// it does not replace one.
			if mtuev, merr := probeMTUFn(r.Hostname, sshInfo.Target, sshInfo.KeyPath); merr == nil {
				if mtuev.Detail != "" {
					if serr := db.SetGlobalSetting(m.DB.Current(), headscale.MTUEvidenceKey(r.Hostname), mtuev.Detail); serr != nil {
						log.Printf("exit-node-monitor: B547 store MTU evidence for %s: %v", r.Hostname, serr)
					}
				}
				if mtuev.BlackHoleRisk() {
					log.Printf("exit-node-monitor: B547 %s path MTU %d < interface MTU %d and tcp_mtu_probing=%s — packets above %d may be black-holed (B544/B546 verdicts will flap until this is fixed)", r.Hostname, mtuev.PMTU6, mtuev.IFMTU, mtuev.Probing, mtuev.PMTU6)
				}
			} else if merr != nil {
				log.Printf("exit-node-monitor: B547 MTU probe for %s failed (%v) — leaving the stored evidence alone", r.Hostname, merr)
			}
		}
		// B548: append this tick's MEASURED sample to the window (an unreadable probe appends
		// nothing — «не смогли спросить» is not a failure) and let the window decide. The
		// COLUMN keeps the CONFIRMED verdict, so the page's banner, the state ladder and the
		// route withhold (B547) all read the same answer.
		nextHistory := recordV6Sample(history, sample)
		if nextHistory != history {
			if serr := db.SetGlobalSetting(m.DB.Current(), V6SamplesKey(r.Hostname), nextHistory); serr != nil {
				log.Printf("exit-node-monitor: B548 store v6 sample window for %s: %v", r.Hostname, serr)
			}
		}
		// B548: HOW LONG a run has to be depends on WHAT is missing. No global address or no
		// v6 default route is a STATIC fact — nothing can leave such a host, whatever the
		// uplink does — so two samples are enough and the route withhold follows quickly. Every
		// other piece is about availability, and availability that fails most of the time (live
		// measurement on emilia: 149 of 240 dials failed — 62%, in bursts) must not flip a row
		// on a run a burst produces anyway: that needs the whole window.
		requiredRun := V6StaticRun
		if pathPieceOK(ev.Pieces, headscale.PathAddr) && pathPieceOK(ev.Pieces, headscale.PathRoute) {
			requiredRun = V6SampleWindow
		}
		effective := confirmedUplink(sample, nextHistory, stored, requiredRun)
		if effective != sample && sample != headscale.UplinkUnknown {
			log.Printf("exit-node-monitor: B548 %s sample %s held at %s — %s", r.Hostname, sample, effective, describeV6Window(nextHistory, requiredRun))
		}
		out[key] = effective
		if relayUplinkToDB(effective) == r.IPv6Uplink {
			continue
		}
		log.Printf("exit-node-monitor: B538/B544 %s IPv6 client path: %s → %s", r.Hostname, stored, ev.Describe())
		if uerr := db.SetExitServerIPv6Uplink(m.DB.Current(), r.Hostname, relayUplinkToDB(effective)); uerr != nil {
			log.Printf("exit-node-monitor: B538 store uplink verdict for %s: %v", r.Hostname, uerr)
		}
	}
	return out
}
