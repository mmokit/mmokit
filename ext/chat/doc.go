// Package chat is mmokit's engine-tier chat service.
//
// Single-instance v1: RAM-authoritative for transient state (subscriptions,
// rate buckets, online presence, message-id TTL index) and Postgres-backed
// for durable state (channel definitions, memberships, mutes). Messages and
// DMs are pure pass-through — no ring buffer, no recent-history-on-join.
//
// It is an optional extension: a game that wants chat imports this package
// and wires it with one call before process.Build:
//
//	chat.Register(process, chat.ServiceOpts{
//	    DefaultChannels: []chat.DefaultChannelDef{
//	        {Slug: "world", Kind: chat.ChannelKindSystemAll, Topic: "World chat"},
//	    },
//	})
//
// See docs/archive/superpowers/specs/2026-05-07-chat-service-design.md.
package chat
