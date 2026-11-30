package chat

import (
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mmokit/mmokit"
	"github.com/mmokit/mmokit/ext/auth"
)

// errServiceNotReady is returned by every typed-op chat handler until
// Service.Init runs and OnReady fires. Should never reach a real client —
// chat ops are post-auth, and Init has long since completed by the time
// any client sends a chat op.
var errServiceNotReady = errors.New("chat service not initialized")

// Register registers the chat service kind on the process, installs the
// per-connection event sender, registers every typed server event and all
// 23 typed-op handlers, and appends chat's Postgres migrations to
// Config.ExtraMigrations.
//
// Must be called BEFORE process.Build. The game must include "chat" in
// --services= when running with --mode=...,service for the kind to be
// instantiated on this process. Register auto-includes "chat" in
// cfg.ServiceKinds when RoleService is in the role set, so the common case
// (single-process dev server) works without --services= flags.
//
// Auth dependency: chat resolves the live auth.Repository via the process's
// AuthResolver (stamped by auth.Register's service at runtime).
// auth.Register must therefore be called BEFORE Register for the
// AuthRepoProvider wiring to succeed — otherwise capability checks degrade
// to "no auth" (deny-all for admin ops).
//
// If opts.UserRateMax is zero, defaults are used (DefaultServiceOpts).
//
// If opts.Repository and opts.RepositoryFactory are both nil, Register
// injects NewPostgresRepository as the factory. Tests inject an in-memory
// mock by setting opts.Repository (chattest.NewMock), which also clears the
// kind's RequiresDB.
//
// Channel passwords are argon2id hashes, so Register applies
// --argon2-concurrency (auth.ApplyArgonConcurrency) like auth's own Register.
func Register(p *mmokit.Process, opts ServiceOpts) error {
	auth.ApplyArgonConcurrency(p)
	// Defaults: a zero UserRateMax means "use defaults". Carry over the
	// caller's Repository / RepositoryFactory / DefaultChannels /
	// AuthRepoProvider / OnReady so injection points survive the merge.
	if opts.UserRateMax == 0 {
		base := DefaultServiceOpts()
		base.Repository = opts.Repository
		base.RepositoryFactory = opts.RepositoryFactory
		base.DefaultChannels = opts.DefaultChannels
		base.AuthRepoProvider = opts.AuthRepoProvider
		base.OnReady = opts.OnReady
		opts = base
	}
	if opts.Repository == nil && opts.RepositoryFactory == nil {
		opts.RepositoryFactory = func(pool *pgxpool.Pool) Repository {
			return NewPostgresRepository(pool)
		}
	}

	// AuthRepoProvider: if not injected by the caller, resolve lazily via
	// the process's AuthResolver. *auth.Service implements both Resolver
	// and exposes Repository(); other Resolver implementations (custom
	// auth backends, tests) won't satisfy this and chat will fall back to
	// no-auth-aware capability checking. Lazy because auth's OnReady fires
	// at Init time, after auth.Register returns — chat's Init runs
	// in the same lifecycle phase, so by the time the provider is called
	// the resolver is populated.
	if opts.AuthRepoProvider == nil {
		opts.AuthRepoProvider = func() auth.Repository {
			cfg := p.Config()
			if cfg == nil || cfg.AuthResolver == nil {
				return nil
			}
			if svc, ok := cfg.AuthResolver.(*auth.Service); ok {
				return svc.Repository()
			}
			return nil
		}
	}

	// The console-handler slot bridges the gap between registration
	// (pre-Build) and the live *Service that only exists after
	// Service.Init runs. Typed-op handlers below resolve it lazily
	// through the same getSvc closure.
	setSvc, getSvc := NewServiceSlot()
	prev := opts.OnReady
	opts.OnReady = func(svc *Service) {
		setSvc(svc)
		// Wire the per-conn typed-event sender. Chat's fanout paths
		// resolve sendEventFn at send time, so installing the closure
		// here makes every subsequent fanout reach real clients.
		svc.SetSendEventFn(func(connID uint32, event any) {
			if event == nil || p.ConnMgr == nil {
				return
			}
			frame := eventFrame(p, event)
			if frame == nil {
				return
			}
			p.ConnMgr.SendReliable(connID, frame)
		})
		if prev != nil {
			prev(svc)
		}
	}

	if err := p.RegisterService(Kind(opts)); err != nil {
		return fmt.Errorf("chat.Register: %w", err)
	}

	p.AppendExtraMigrations(MigrationsFS())

	// Register every chat-emitted typed server event with the codec
	// before Build() runs, so any later send path can resolve typeIDs.
	for _, ev := range serverEvents {
		ev.register(p)
	}

	// Register all 23 typed-op chat handlers. All RouteGatewayLocal —
	// chat doesn't need cell-routed dispatch (no ECS access, no per-
	// player cell affinity). HandleSessionEnter / HandleSessionLeave
	// are intentionally NOT registered as wire-accessible ops: they
	// represent gateway-internal presence transitions driven by the
	// service.Bus subscription wired in Service.Init. Exposing them on
	// the wire would let clients forge presence.
	registerTypedOps(p, getSvc)

	// Auto-include "chat" in cfg.ServiceKinds when this process WILL
	// host services (RoleService is in the mode), so that operators
	// running with default flags don't have to also pass --services=chat.
	cfg := p.Config()
	roles, _ := mmokit.ParseRoles(cfg.Mode)
	if roles.Has(mmokit.RoleService) {
		already := false
		for _, k := range cfg.ServiceKinds {
			if k == KindName {
				already = true
				break
			}
		}
		if !already {
			cfg.ServiceKinds = append(cfg.ServiceKinds, KindName)
		}
	}

	if reg := p.CmdRegistry(); reg != nil {
		if err := RegisterConsoleCommands(reg, getSvc, opts.AuthRepoProvider); err != nil {
			return fmt.Errorf("chat.Register: console: %w", err)
		}
	}

	return nil
}

// serverEvent binds one chat-emitted typed server event to its registration
// and its frame encoder.
type serverEvent struct {
	register func(mmokit.WireSource)
	// frame encodes event when it is this entry's type; ok is false for
	// any other type.
	frame func(src mmokit.WireSource, event any) (frame []byte, ok bool)
}

func eventOf[T any]() serverEvent {
	return serverEvent{
		register: func(src mmokit.WireSource) { mmokit.RegisterEvent[T](src) },
		frame: func(src mmokit.WireSource, event any) ([]byte, bool) {
			ev, ok := event.(*T)
			if !ok {
				return nil, false
			}
			return mmokit.BuildTypedEventFrame(src, ev), true
		},
	}
}

// serverEvents is every typed server event chat emits, in registration order.
// Register registers each one and the per-connection sender frames through
// the same entries, so chat cannot send an event it did not register.
var serverEvents = []serverEvent{
	eventOf[ChatMessageEvent](),
	eventOf[ChatDMEvent](),
	eventOf[ChatMemberJoinedEvent](),
	eventOf[ChatMemberLeftEvent](),
	eventOf[ChatMessageDeletedEvent](),
	eventOf[ChatMutedEvent](),
	eventOf[ChatUnmutedEvent](),
	eventOf[ChatKickedEvent](),
	eventOf[ChatBannedEvent](),
	eventOf[ChatChannelUpdatedEvent](),
	eventOf[ChatChannelGoneEvent](),
	eventOf[ChatMemberRoleChangedEvent](),
	eventOf[ChatRateLimitedEvent](),
	eventOf[ChatChannelsHydratedEvent](),
}

// eventFrame encodes a chat event (a pointer to one of the serverEvents
// types) as a channel-0x00 typed-event frame. It returns nil for any other
// value, and BuildTypedEventFrame returns nil when the encoder guards reject
// a payload (chat events carry player-supplied strings); either way the
// fanout skips this recipient and continues.
func eventFrame(src mmokit.WireSource, event any) []byte {
	for _, ev := range serverEvents {
		if frame, ok := ev.frame(src, event); ok {
			return frame
		}
	}
	return nil
}

// registerTypedOps wires every chat Handle* method into the typed-op
// registry. All entries are RouteGatewayLocal — chat handlers run inline
// on the gateway with no cell forwarding. The closures resolve the live
// service via getSvc so registration can happen before Service.Init.
//
// HandleSessionEnter / HandleSessionLeave are intentionally NOT registered
// here — those are driven by service.Bus subscriptions wired in
// Service.Init and must not be exposed on the wire (clients forging
// presence would be a trust hole).
func registerTypedOps(p *mmokit.Process, getSvc ServiceProvider) {
	// --- Player ops ---
	mmokit.RegisterOp(p, mmokit.RouteGatewayLocal,
		func(opCtx *mmokit.OpContext, req *ChatSendRequest) (*ChatSendResponse, error) {
			svc := getSvc()
			if svc == nil {
				return nil, errServiceNotReady
			}
			return svc.HandleSend(opCtx, req)
		})
	mmokit.RegisterOp(p, mmokit.RouteGatewayLocal,
		func(opCtx *mmokit.OpContext, req *ChatSendDMRequest) (*ChatSendDMResponse, error) {
			svc := getSvc()
			if svc == nil {
				return nil, errServiceNotReady
			}
			return svc.HandleSendDM(opCtx, req)
		})
	mmokit.RegisterOp(p, mmokit.RouteGatewayLocal,
		func(opCtx *mmokit.OpContext, req *ChatJoinRequest) (*ChatJoinResponse, error) {
			svc := getSvc()
			if svc == nil {
				return nil, errServiceNotReady
			}
			return svc.HandleJoin(opCtx, req)
		})
	mmokit.RegisterOp(p, mmokit.RouteGatewayLocal,
		func(opCtx *mmokit.OpContext, req *ChatLeaveRequest) (*ChatLeaveResponse, error) {
			svc := getSvc()
			if svc == nil {
				return nil, errServiceNotReady
			}
			return svc.HandleLeave(opCtx, req)
		})
	mmokit.RegisterOp(p, mmokit.RouteGatewayLocal,
		func(opCtx *mmokit.OpContext, req *ChatCreateRequest) (*ChatCreateResponse, error) {
			svc := getSvc()
			if svc == nil {
				return nil, errServiceNotReady
			}
			return svc.HandleCreate(opCtx, req)
		})
	mmokit.RegisterOp(p, mmokit.RouteGatewayLocal,
		func(opCtx *mmokit.OpContext, req *ChatListChannelsRequest) (*ChatListChannelsResponse, error) {
			svc := getSvc()
			if svc == nil {
				return nil, errServiceNotReady
			}
			return svc.HandleListChannels(opCtx, req)
		})
	mmokit.RegisterOp(p, mmokit.RouteGatewayLocal,
		func(opCtx *mmokit.OpContext, req *ChatListMembersRequest) (*ChatListMembersResponse, error) {
			svc := getSvc()
			if svc == nil {
				return nil, errServiceNotReady
			}
			return svc.HandleListMembers(opCtx, req)
		})
	mmokit.RegisterOp(p, mmokit.RouteGatewayLocal,
		func(opCtx *mmokit.OpContext, req *ChatRenameChannelRequest) (*ChatRenameChannelResponse, error) {
			svc := getSvc()
			if svc == nil {
				return nil, errServiceNotReady
			}
			return svc.HandleRenameChannel(opCtx, req)
		})
	mmokit.RegisterOp(p, mmokit.RouteGatewayLocal,
		func(opCtx *mmokit.OpContext, req *ChatSetTopicRequest) (*ChatSetTopicResponse, error) {
			svc := getSvc()
			if svc == nil {
				return nil, errServiceNotReady
			}
			return svc.HandleSetTopic(opCtx, req)
		})
	mmokit.RegisterOp(p, mmokit.RouteGatewayLocal,
		func(opCtx *mmokit.OpContext, req *ChatSetSlowModeRequest) (*ChatSetSlowModeResponse, error) {
			svc := getSvc()
			if svc == nil {
				return nil, errServiceNotReady
			}
			return svc.HandleSetSlowMode(opCtx, req)
		})

	// --- Membership-mutation ops ---
	mmokit.RegisterOp(p, mmokit.RouteGatewayLocal,
		func(opCtx *mmokit.OpContext, req *ChatAddMemberRequest) (*ChatAddMemberResponse, error) {
			svc := getSvc()
			if svc == nil {
				return nil, errServiceNotReady
			}
			return svc.HandleAddMember(opCtx, req)
		})
	mmokit.RegisterOp(p, mmokit.RouteGatewayLocal,
		func(opCtx *mmokit.OpContext, req *ChatRemoveMemberRequest) (*ChatRemoveMemberResponse, error) {
			svc := getSvc()
			if svc == nil {
				return nil, errServiceNotReady
			}
			return svc.HandleRemoveMember(opCtx, req)
		})
	mmokit.RegisterOp(p, mmokit.RouteGatewayLocal,
		func(opCtx *mmokit.OpContext, req *ChatBulkSetMembersRequest) (*ChatBulkSetMembersResponse, error) {
			svc := getSvc()
			if svc == nil {
				return nil, errServiceNotReady
			}
			return svc.HandleBulkSetMembers(opCtx, req)
		})
	mmokit.RegisterOp(p, mmokit.RouteGatewayLocal,
		func(opCtx *mmokit.OpContext, req *ChatRegisterChannelRequest) (*ChatRegisterChannelResponse, error) {
			svc := getSvc()
			if svc == nil {
				return nil, errServiceNotReady
			}
			return svc.HandleRegisterChannel(opCtx, req)
		})
	mmokit.RegisterOp(p, mmokit.RouteGatewayLocal,
		func(opCtx *mmokit.OpContext, req *ChatUnregisterChannelRequest) (*ChatUnregisterChannelResponse, error) {
			svc := getSvc()
			if svc == nil {
				return nil, errServiceNotReady
			}
			return svc.HandleUnregisterChannel(opCtx, req)
		})
	mmokit.RegisterOp(p, mmokit.RouteGatewayLocal,
		func(opCtx *mmokit.OpContext, req *ChatSetMemberRoleRequest) (*ChatSetMemberRoleResponse, error) {
			svc := getSvc()
			if svc == nil {
				return nil, errServiceNotReady
			}
			return svc.HandleSetMemberRole(opCtx, req)
		})

	// --- Moderation ops ---
	mmokit.RegisterOp(p, mmokit.RouteGatewayLocal,
		func(opCtx *mmokit.OpContext, req *ChatDeleteMessageRequest) (*ChatDeleteMessageResponse, error) {
			svc := getSvc()
			if svc == nil {
				return nil, errServiceNotReady
			}
			return svc.HandleDeleteMessage(opCtx, req)
		})
	mmokit.RegisterOp(p, mmokit.RouteGatewayLocal,
		func(opCtx *mmokit.OpContext, req *ChatMuteUserRequest) (*ChatMuteUserResponse, error) {
			svc := getSvc()
			if svc == nil {
				return nil, errServiceNotReady
			}
			return svc.HandleMuteUser(opCtx, req)
		})
	mmokit.RegisterOp(p, mmokit.RouteGatewayLocal,
		func(opCtx *mmokit.OpContext, req *ChatUnmuteUserRequest) (*ChatUnmuteUserResponse, error) {
			svc := getSvc()
			if svc == nil {
				return nil, errServiceNotReady
			}
			return svc.HandleUnmuteUser(opCtx, req)
		})
	mmokit.RegisterOp(p, mmokit.RouteGatewayLocal,
		func(opCtx *mmokit.OpContext, req *ChatKickRequest) (*ChatKickResponse, error) {
			svc := getSvc()
			if svc == nil {
				return nil, errServiceNotReady
			}
			return svc.HandleKickFromChannel(opCtx, req)
		})
	mmokit.RegisterOp(p, mmokit.RouteGatewayLocal,
		func(opCtx *mmokit.OpContext, req *ChatBanRequest) (*ChatBanResponse, error) {
			svc := getSvc()
			if svc == nil {
				return nil, errServiceNotReady
			}
			return svc.HandleBanFromChannel(opCtx, req)
		})
	mmokit.RegisterOp(p, mmokit.RouteGatewayLocal,
		func(opCtx *mmokit.OpContext, req *ChatUnbanRequest) (*ChatUnbanResponse, error) {
			svc := getSvc()
			if svc == nil {
				return nil, errServiceNotReady
			}
			return svc.HandleUnbanFromChannel(opCtx, req)
		})
	mmokit.RegisterOp(p, mmokit.RouteGatewayLocal,
		func(opCtx *mmokit.OpContext, req *ChatBroadcastRequest) (*ChatBroadcastResponse, error) {
			svc := getSvc()
			if svc == nil {
				return nil, errServiceNotReady
			}
			return svc.HandleBroadcastSystem(opCtx, req)
		})
}
