package admin

import (
	"encoding/json"
	"sync"
	"time"

	"github.com/mmokit/mmokit/ext/auth"
	"github.com/mmokit/mmokit/pkg/admintopic"
	"github.com/mmokit/mmokit/pkg/universe"
)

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

// adminPanelRegistries maps each *universe.Process to its PanelRegistry,
// allowing games to register panels before the admin Server is built. The
// factory below pulls the same registry into the Server it constructs, so
// game-registered panels appear in /admin/api/panels.
var (
	adminPanelMu  sync.Mutex
	adminPanelMap = map[*universe.Process]*PanelRegistry{}
)

func adminPanelRegistry(c *universe.Process) *PanelRegistry {
	adminPanelMu.Lock()
	defer adminPanelMu.Unlock()
	r, ok := adminPanelMap[c]
	if !ok {
		r = NewPanelRegistry()
		adminPanelMap[c] = r
	}
	return r
}

// adminLogRingMap caches the *LogRing per *universe.Process so the
// in-process log pump and the remote-log callback both append to the
// same ring (and the admin Server reads from that same ring).
var (
	adminLogRingMu  sync.Mutex
	adminLogRingMap = map[*universe.Process]*LogRing{}
)

func adminLogRing(c *universe.Process, cap int) *LogRing {
	adminLogRingMu.Lock()
	defer adminLogRingMu.Unlock()
	r, ok := adminLogRingMap[c]
	if !ok {
		r = NewLogRing(cap)
		adminLogRingMap[c] = r
	}
	return r
}

// remoteAdminTopicBridge returns the OnRemoteAdminTopic callback that
// re-publishes forwarded host events onto this coordinator's local bus. The
// payload is the sender's pre-marshaled JSON; json.RawMessage embeds it
// verbatim when the SSE writer marshals, so dashboard subscribers see the
// same shape as a local publish.
func remoteAdminTopicBridge(c *universe.Process) func(topic string, payload []byte) {
	bus := admintopic.BusFor(c)
	return func(topic string, payload []byte) {
		bus.Publish(topic, json.RawMessage(payload))
	}
}

// RegisterPanel adds a game-defined panel to the dashboard sidebar. The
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
func RegisterPanel(coord *universe.Process, def PanelDef) error {
	return adminPanelRegistry(coord).Register(def)
}

// Register links the admin dashboard into p: it installs the factory that
// builds the Server on a coordinator (Config.Admin.ServerFactory) and applies
// --argon2-concurrency to the argon2id limiter operator logins use. Whether
// the dashboard actually mounts is still Config.Admin's (--admin-enabled,
// --admin-listen) and needs a Store with admin operators (Config.DBStore).
// Call it before p.Build (Start builds), since Build decides whether the
// dashboard runs. A binary that never calls it has no dashboard and
// links none of this package.
func Register(p *universe.Process) {
	auth.ApplyArgonConcurrency(p)
	p.Config().Admin.ServerFactory = newServerFactory()
}

// newServerFactory returns the factory that constructs the Server from a
// *universe.Process and its config. The returned closure satisfies
// universe.AdminConfig.ServerFactory without exposing this package's types
// to the universe layer (which can't import ext/admin because ext/admin
// imports universe).
func newServerFactory() func(*universe.Process) universe.AdminServer {
	return func(c *universe.Process) universe.AdminServer {
		cfg := c.Cfg()
		ac := cfg.Admin
		view := NewLocalClusterView(c)
		// OperatorRepo is sourced from the process's Store. Build turns
		// the dashboard off (or panics, when --admin-enabled was explicit)
		// if DBStore is nil, so the dereference here is safe.
		operatorRepo := cfg.DBStore.AdminOperators()
		ring := adminLogRing(c, 0)
		bus := admintopic.BusFor(c)
		server := NewServer(ServerOpts{
			View:         view,
			Registry:     c.CmdRegistry(),
			Dispatcher:   c.CmdDispatcher(),
			SessionStore: NewMemorySessionStore(),
			Panels:       adminPanelRegistry(c),
			Bus:          bus,
			LogRing:      ring,
			LocalHostID:  localLogID(cfg),
			Logger:       c.Log,
			Process:      c,
			OperatorRepo: operatorRepo,
			Config: Config{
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
				le := LogEntry{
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
