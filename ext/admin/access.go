package admin

import (
	"net/http"
	"slices"
	"strings"

	"github.com/mmokit/mmokit/pkg/cmdsys"
)

// routeAccess says how an /admin/api route is authorized. Every route Mount
// registers comes from apiRoutes and must name one; the zero value is
// refused at mount, so a new route cannot be added without deciding.
type routeAccess uint8

const (
	accessUnset routeAccess = iota
	// accessPublic needs no session: only login, whose gate is the lockout.
	accessPublic
	// accessSession needs a session and no grant: the operator's own session
	// view and logout.
	accessSession
	// accessRead is a read of one dashboard area and needs readGrant(area).
	accessRead
	// accessGrant needs the route's fixed grant (a write outside cmdsys).
	accessGrant
	// accessPerItem routes authorize each item they serve in the handler:
	// the command catalog (each verb's own capability), the panel list
	// (panels the operator may read) and the stream (streamGrant per topic).
	accessPerItem
)

// apiRoute is one /admin/api route: its mux pattern, how it is authorized,
// and its handler.
type apiRoute struct {
	pattern string
	access  routeAccess
	area    string            // accessRead: the area readGrant names
	grant   cmdsys.Capability // accessGrant: the grant the route needs
	handle  func(*Server, http.ResponseWriter, *http.Request)
}

// apiRoutes returns every /admin/api route Mount registers; Mount, the
// session's access set and the RBAC tests all read this one table. It is a
// function, not a var, because handlers reach back into it (accessFor).
func apiRoutes() []apiRoute {
	return []apiRoute{
		// Auth. Login is unauthenticated (the lockout is its only gate).
		{pattern: "/admin/api/auth/login", access: accessPublic, handle: (*Server).handleLogin},
		{pattern: "/admin/api/auth/logout", access: accessSession, handle: (*Server).handleLogout},
		{pattern: "/admin/api/auth/session", access: accessSession, handle: (*Server).handleSession},

		// Reads.
		{pattern: "/admin/api/cluster", access: accessRead, area: "cluster", handle: (*Server).handleCluster},
		{pattern: "/admin/api/cells", access: accessRead, area: "cells", handle: (*Server).handleCells},
		{pattern: "/admin/api/cells/", access: accessRead, area: "cells", handle: (*Server).handleCells},
		{pattern: "/admin/api/hosts", access: accessRead, area: "hosts", handle: (*Server).handleHosts},
		{pattern: "/admin/api/gateways", access: accessRead, area: "gateways", handle: (*Server).handleGateways},
		{pattern: "/admin/api/players", access: accessRead, area: "players", handle: (*Server).handlePlayers},
		{pattern: "/admin/api/players/", access: accessRead, area: "players", handle: (*Server).handlePlayers},
		{pattern: "/admin/api/events", access: accessRead, area: "events", handle: (*Server).handleEvents},
		{pattern: "/admin/api/perf/", access: accessRead, area: "perf", handle: (*Server).handlePerf},
		{pattern: "/admin/api/audit", access: accessRead, area: "audit", handle: (*Server).handleAudit},
		{pattern: "/admin/api/logs/recent", access: accessRead, area: "logs", handle: (*Server).handleLogsRecent},
		{pattern: "/admin/api/logs/categories", access: accessRead, area: "logs", handle: (*Server).handleLogCategories},

		// Writes outside cmdsys: the category toggle needs log.set's capability.
		{pattern: "/admin/api/logs/categories/", access: accessGrant, grant: logSetCapability, handle: (*Server).handleLogToggle},

		// Per item.
		{pattern: "/admin/api/panels", access: accessPerItem, handle: (*Server).handlePanels},
		{pattern: "/admin/api/commands", access: accessPerItem, handle: (*Server).handleCommandsList},
		{pattern: "/admin/api/commands/", access: accessPerItem, handle: (*Server).handleCommand},
		{pattern: "/admin/api/stream", access: accessPerItem, handle: (*Server).handleStream},
	}
}

// readGrantPrefix and streamGrantPrefix name the read and stream grants:
// admin.read.<area> and admin.stream.<topic>. cmdsys patterns apply, so
// admin.read.* grants every read and !admin.stream.logs denies one topic.
const (
	readGrantPrefix   = "admin.read."
	streamGrantPrefix = "admin.stream."
)

// readGrant is the grant a read of area needs.
func readGrant(area string) cmdsys.Capability { return cmdsys.Capability(readGrantPrefix + area) }

// streamGrant is the grant a stream subscription to topic needs.
func streamGrant(topic string) cmdsys.Capability {
	return cmdsys.Capability(streamGrantPrefix + topic)
}

// builtinTopics are the stream topics the engine publishes: the admin
// publishers (cells, hosts, gateways, players, events, topology, alerts),
// the log pump (logs), tune.set (tunables), and world.changed, which the
// world.* verbs of a game with a hand-authored world publish for the
// dashboard's world editor. Game topics become known when a registered panel
// names them (PanelDef.Topics); every other topic is refused.
var builtinTopics = []string{
	"alerts", "cells", "events", "gateways", "hosts", "logs", "players",
	"topology", "tunables", "world.changed",
}

// knownTopic reports whether topic is a builtin or named by a registered panel.
func (s *Server) knownTopic(topic string) bool {
	if slices.Contains(builtinTopics, topic) {
		return true
	}
	if s.panels == nil {
		return false
	}
	for _, def := range s.panels.List() {
		if slices.Contains(def.Topics, topic) {
			return true
		}
	}
	return false
}

// mayStream reports whether caller may subscribe to topic: it is known and
// caller holds streamGrant(topic).
func (s *Server) mayStream(caller cmdsys.Caller, topic string) bool {
	return s.knownTopic(topic) && cmdsys.Check(caller, streamGrant(topic))
}

// panelReadable reports whether caller may read every source panel def
// draws on: each topic it streams, and the read route its InitialFetch
// names. An InitialFetch outside apiRoutes' reads gates nothing here.
func (s *Server) panelReadable(caller cmdsys.Caller, def PanelDef) bool {
	for _, t := range def.Topics {
		if !s.mayStream(caller, t) {
			return false
		}
	}
	if def.InitialFetch == "" {
		return true
	}
	path, _, _ := strings.Cut(def.InitialFetch, "?")
	rt, ok := routeFor(path)
	return !ok || rt.access != accessRead || cmdsys.Check(caller, readGrant(rt.area))
}

// routeFor returns the apiRoutes entry the mux would pick for path: the
// exact pattern, else the longest subtree pattern (trailing slash) it falls
// under.
func routeFor(path string) (apiRoute, bool) {
	var best apiRoute
	found := false
	for _, rt := range apiRoutes() {
		switch {
		case rt.pattern == path:
			return rt, true
		case strings.HasSuffix(rt.pattern, "/") && strings.HasPrefix(path, rt.pattern) &&
			(!found || len(rt.pattern) > len(best.pattern)):
			best, found = rt, true
		}
	}
	return best, found
}

// sessionAccess is the caller's effective read set, returned with the
// session so the dashboard shows only what it may read without
// re-implementing grant matching.
type sessionAccess struct {
	// Reads are the areas whose admin.read.<area> the caller holds.
	Reads []string `json:"reads"`
	// Topics are the known stream topics the caller may subscribe to.
	Topics []string `json:"topics"`
}

// accessFor computes caller's sessionAccess from apiRoutes and the known
// topics.
func (s *Server) accessFor(caller cmdsys.Caller) sessionAccess {
	out := sessionAccess{Reads: []string{}, Topics: []string{}}
	for _, rt := range apiRoutes() {
		if rt.access == accessRead && !slices.Contains(out.Reads, rt.area) &&
			cmdsys.Check(caller, readGrant(rt.area)) {
			out.Reads = append(out.Reads, rt.area)
		}
	}
	topics := slices.Clone(builtinTopics)
	if s.panels != nil {
		for _, def := range s.panels.List() {
			topics = append(topics, def.Topics...)
		}
	}
	slices.Sort(topics)
	for _, t := range slices.Compact(topics) {
		if cmdsys.Check(caller, streamGrant(t)) {
			out.Topics = append(out.Topics, t)
		}
	}
	slices.Sort(out.Reads)
	return out
}
