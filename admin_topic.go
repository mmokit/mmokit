package mmokit

import (
	"github.com/mmokit/mmokit/pkg/admintopic"
	"github.com/mmokit/mmokit/pkg/universe"
)

// catAdmin tags engine-side admin plumbing logs (topic forward drops, etc.).
// Registered in mmokit.New.
const catAdmin = "admin"

// PublishAdminTopic publishes payload on topic to the admin dashboard's
// SSE multiplexer. Game-registered admin panels subscribe to topics by
// name (PanelDef.Topics in ext/admin) — this is the matching push surface.
//
// The dashboard streams a game topic only when a registered panel names it
// in its Topics, and only to operators holding admin.stream.<topic>; a
// topic no panel names is refused like any unknown topic.
//
// No-op when no subscribers are listening, including in a binary that does
// not link the dashboard (ext/admin). Safe to call from any goroutine. The
// bus is per-Process so test fixtures get isolation.
//
// On a remote host- or service-role process (distributed mode) the local
// bus has no subscribers — the admin SSE server lives on the coordinator —
// so the payload is JSON-marshaled and forwarded over MeshControl instead.
// Best-effort: dropped (with a catAdmin log line) when the control
// stream is down. Callers need no changes either way.
func PublishAdminTopic(coord *universe.Process, topic string, payload any) {
	admintopic.Publish(coord, topic, payload)
}
