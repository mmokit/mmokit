package mmokit

import (
	"encoding/json"
	"sync"
	"time"

	"github.com/mmokit/mmokit/pkg/admin"
	"github.com/mmokit/mmokit/pkg/universe"
)

// catAdmin tags engine-side admin plumbing logs (topic forward drops, etc.).
// Registered in mmokit.New.
const catAdmin = "admin"

// AdminPanelDef is the mmokit facade alias for admin.PanelDef. Games register
// custom dashboard panels via mmokit.RegisterAdminPanel.
type AdminPanelDef = admin.PanelDef

// localLogID resolves the label stamped on in-process log entries from
// this process. Prefers an explicit --host-id, falls back to --gateway-id,
// then derives a role-based default ("coordinator", "gateway", "host")
// so the log tail shows a meaningful node name rather than "local".
func localLogID(cfg universe.Config) string {
	if cfg.HostID != "" {
		return cfg.HostID
	}
	if cfg.GatewayID != "" {
		return cfg.GatewayID
	}
	roles, _ := universe.ParseRoles(cfg.Mode)
	switch {
	case roles.Has(universe.RoleCoordinator):
		return "coordinator"
	case roles.Has(universe.RoleHost):
		return "host"
	case roles.Has(universe.RoleGateway):
		return "gateway"
	default:
		return "local"
	}
}

// AdminConfig is the facade alias for universe.AdminConfig.
type AdminConfig = universe.AdminConfig

// adminPanelRegistries maps each *universe.Process to its admin.PanelRegistry,
// allowing games to register panels before the admin Server is built. The
// factory below pulls the same registry into the Server it constructs, so
// game-registered panels appear in /admin/api/panels.
var (
	adminPanelMu  sync.Mutex
	adminPanelMap = map[*universe.Process]*admin.PanelRegistry{}
)

func adminPanelRegistry(c *universe.Process) *admin.PanelRegistry {
	adminPanelMu.Lock()
	defer adminPanelMu.Unlock()
	r, ok := adminPanelMap[c]
	if !ok {
		r = admin.NewPanelRegistry()
		adminPanelMap[c] = r
	}
	return r
}

// adminLogRingMap caches the *admin.LogRing per *universe.Process so the
// in-process log pump and the remote-log callback both append to the
// same ring (and the admin Server reads from that same ring).
var (
	adminLogRingMu  sync.Mutex
	adminLogRingMap = map[*universe.Process]*admin.LogRing{}
)

func adminLogRing(c *universe.Process, cap int) *admin.LogRing {
	adminLogRingMu.Lock()
	defer adminLogRingMu.Unlock()
	r, ok := adminLogRingMap[c]
	if !ok {
		r = admin.NewLogRing(cap)
		adminLogRingMap[c] = r
	}
	return r
}

// PublishAdminTopic publishes payload on topic to the admin dashboard's
// SSE multiplexer. Game-registered admin panels subscribe to topics by
// name (PanelDef.Topics) — this is the matching push surface.
//
// The dashboard streams a game topic only when a registered panel names it
// in its Topics, and only to operators holding admin.stream.<topic>; a
// topic no panel names is refused like any unknown topic.
//
// No-op when no subscribers are listening. Safe to call from any
// goroutine. The bus is per-Process so test fixtures get isolation.
//
// On a remote host- or service-role process (distributed mode) the local
// bus has no subscribers — the admin SSE server lives on the coordinator —
// so the payload is JSON-marshaled and forwarded over MeshControl instead.
// Best-effort: dropped (with a catAdmin log line) when the control
// stream is down. Callers need no changes either way.
func PublishAdminTopic(coord *universe.Process, topic string, payload any) {
	admin.PublishTopic(coord, topic, payload)
}

// remoteAdminTopicBridge returns the OnRemoteAdminTopic callback that
// re-publishes forwarded host events onto this coordinator's local bus. The
// payload is the sender's pre-marshaled JSON; json.RawMessage embeds it
// verbatim when the SSE writer marshals, so dashboard subscribers see the
// same shape as a local publish.
func remoteAdminTopicBridge(c *universe.Process) func(topic string, payload []byte) {
	bus := admin.BusFor(c)
	return func(topic string, payload []byte) {
		bus.Publish(topic, json.RawMessage(payload))
	}
}

// RegisterAdminPanel adds a game-defined panel to the dashboard sidebar. The
// dashboard SPA reads /admin/api/panels at boot and renders any registered
// panel reflectively from this metadata. Returns an error on duplicate IDs
// or empty PanelDef.ID.
//
// The panel's Topics become streamable topics, each behind the grant
// admin.stream.<topic>; /admin/api/panels lists the panel only to an
// operator holding every one of them.
//
// Call BEFORE the admin Server is built (i.e. before Process.Start). The
// engine-shipped builtins (Cluster, Hosts, Players, etc.) register
// automatically on NewServer; games add to the same registry here.
func RegisterAdminPanel(coord *universe.Process, def AdminPanelDef) error {
	return adminPanelRegistry(coord).Register(def)
}

// DefaultAdminServerFactory returns a factory that constructs the
// engine-shipped admin.Server from a *universe.Process and its config.
// Set on universe.Config.Admin.ServerFactory when wiring a coordinator
// that wants the admin dashboard.
//
// The returned closure satisfies universe.AdminConfig.ServerFactory
// without exposing pkg/admin types to the universe layer (which can't
// import pkg/admin because pkg/admin imports universe).
func DefaultAdminServerFactory() func(*universe.Process) universe.AdminServer {
	return func(c *universe.Process) universe.AdminServer {
		cfg := c.Cfg()
		ac := cfg.Admin
		view := admin.NewLocalClusterView(c)
		// OperatorRepo is sourced from the cluster Postgres store. Build
		// panics earlier if DBStore is nil when Admin.Enabled is set, so
		// the dereference here is safe.
		operatorRepo := cfg.DBStore.AdminOperators()
		ring := adminLogRing(c, 0)
		bus := admin.BusFor(c)
		server := admin.NewServer(admin.ServerOpts{
			View:         view,
			Registry:     c.CmdRegistry(),
			Dispatcher:   c.CmdDispatcher(),
			SessionStore: admin.NewMemorySessionStore(),
			Panels:       adminPanelRegistry(c),
			Bus:          bus,
			LogRing:      ring,
			LocalHostID:  localLogID(cfg),
			Logger:       c.Log,
			Process:      c,
			OperatorRepo: operatorRepo,
			Config: admin.Config{
				SessionTTL:        ac.SessionTTL,
				LockoutMax:        ac.LockoutMaxAttempts,
				LockoutWin:        ac.LockoutWindow,
				AuditCap:          ac.AuditCap,
				DevInsecureCookie: cfg.DevInsecureCookie,
				BootstrapFile:     ac.BootstrapFile,
				TrustedProxies:    cfg.TrustedProxies,
			},
		})
		// Bridge remote-host LogBatches into the same ring + bus that
		// the in-process logPump feeds — so the admin /logs SSE topic
		// surfaces local + remote lines uniformly.
		c.OnRemoteLogBatch(func(entries []universe.RemoteLogEntry) {
			for _, e := range entries {
				le := admin.LogEntry{
					Host: e.HostID,
					Cat:  e.Cat,
					Msg:  e.Msg,
					T:    time.UnixMilli(e.TimeMs),
				}
				ring.Append(le)
				bus.Publish("logs", le)
			}
		})
		// Bridge remote-host admin topic publishes (tunables echoes, game
		// panel data) into the same bus the SSE multiplexer reads.
		c.OnRemoteAdminTopic(remoteAdminTopicBridge(c))
		return server
	}
}
