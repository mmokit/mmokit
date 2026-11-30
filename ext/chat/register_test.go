package chat_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/mmokit/mmokit"
	"github.com/mmokit/mmokit/ext/chat"
	"github.com/mmokit/mmokit/ext/chat/chattest"
	"github.com/mmokit/mmokit/pkg/service"
	"github.com/mmokit/mmokit/pkg/services/auth"
	"github.com/mmokit/mmokit/pkg/services/auth/authtest"
)

// registerWithMock registers chat on p over an in-memory repository, as
// Register does for a game but without Postgres. A non-nil authRepo is
// injected as the AuthRepoProvider; nil leaves Register's AuthResolver
// fallback in place.
func registerWithMock(t *testing.T, p *mmokit.Process, repo chat.Repository, authRepo auth.Repository) {
	t.Helper()
	opts := chat.DefaultServiceOpts()
	opts.Repository = repo
	if authRepo != nil {
		opts.AuthRepoProvider = func() auth.Repository { return authRepo }
	}
	if err := chat.Register(p, opts); err != nil {
		t.Fatalf("chat.Register: %v", err)
	}
}

// TestChat_Register_RegistersTypedEvents verifies that Register populates
// the typed-event codec registry — the side effect that confirms the
// codec-side wiring is in place. Pick one representative event; if any are
// missing the serverEvents registration short-circuited.
//
// Bus-driven presence is covered by TestChat_BusDrivesPresence below.
func TestChat_Register_RegistersTypedEvents(t *testing.T) {
	p := mmokit.New(mmokit.Config{Mode: "all", HTTPPort: -1})
	registerWithMock(t, p, chattest.NewMock(), nil)

	id := mmokit.TypeIDOf(reflect.TypeOf(chat.ChatMessageEvent{}))
	if got, ok := p.Wire().ServerEventType(id); !ok || got == nil {
		t.Errorf("chat ChatMessageEvent not registered after chat.Register")
	}
}

// TestChat_ServiceLifecycleEndToEnd verifies that registering BOTH the
// auth and chat services against in-memory mocks completes without error
// and the chat-emitted typed-event registry is populated. Equivalent to the
// wiring step on a fresh dev-server start (mmokit.RegisterAuthService then
// chat.Register), short of starting the process; TestChatRoundTrip in
// examples/4node-basic runs the started path.
func TestChat_ServiceLifecycleEndToEnd(t *testing.T) {
	p := mmokit.New(mmokit.Config{Mode: "all", HTTPPort: -1})

	authRepo := authtest.NewMock()
	if err := mmokit.RegisterAuthServiceWithMock(p, authRepo); err != nil {
		t.Fatalf("RegisterAuthServiceWithMock: %v", err)
	}

	// Pass authRepo explicitly so chat's AuthRepoProvider yields a live
	// auth.Repository (capability checks succeed). When nil, Register
	// falls back to the AuthResolver path, which only resolves at
	// Service.Init time after auth's OnReady fires.
	registerWithMock(t, p, chattest.NewMock(), authRepo)

	// Confirm the typed-event registry is populated for at least three
	// representative events.
	for _, evType := range []reflect.Type{
		reflect.TypeOf(chat.ChatMessageEvent{}),
		reflect.TypeOf(chat.ChatChannelsHydratedEvent{}),
		reflect.TypeOf(chat.ChatRateLimitedEvent{}),
	} {
		id := mmokit.TypeIDOf(evType)
		if _, ok := p.Wire().ServerEventType(id); !ok {
			t.Errorf("typed-event registry missing %s", evType.Name())
		}
	}
}

// TestChat_BusDrivesPresence verifies the bus-driven session-presence
// contract: publishing service.SessionEnterEvent / SessionLeaveEvent on
// the per-process bus drives the same presence transitions on the live
// *chat.Service that the legacy Process.chatHook path used to. This is
// the contract Task 6 wired (chat subscribes at Init) and Task 7 wired
// (gateway publishes on auth-success / disconnect).
//
// The test drives chat.NewTestServiceWithBus directly so it can publish on
// a bus it holds. The shape is identical to production: chat.Service.Init
// subscribes to the bus passed in via service.Context, and Publish is a
// synchronous fan-out.
func TestChat_BusDrivesPresence(t *testing.T) {
	bus := service.NewBus("test-proc")
	chatRepo := chattest.NewMock()

	// Bootstrap the chat service against the supplied bus. Init runs
	// synchronously and registers Subscribers for SessionEnterEvent /
	// SessionLeaveEvent before this returns.
	svc := chat.NewTestServiceWithBus(t, chatRepo, []chat.DefaultChannelDef{
		{Slug: "world", Kind: chat.ChannelKindSystemAll, Topic: "World"},
	}, bus)

	// Drive a login transition by publishing on the bus — the same shape
	// the gateway's onAuthSuccess uses in production.
	uid := uuid.New().String()
	service.Publish(bus, service.SessionEnterEvent{
		ConnID:    42,
		UserID:    uid,
		Username:  "alice",
		GatewayID: "gw-1",
	})

	if got := svc.OnlineCount(); got != 1 {
		t.Fatalf("OnlineCount=%d after SessionEnterEvent, want 1", got)
	}

	// Drive a logout — confirm it tears down presence.
	service.Publish(bus, service.SessionLeaveEvent{
		ConnID:    42,
		UserID:    uid,
		GatewayID: "gw-1",
	})

	if got := svc.OnlineCount(); got != 0 {
		t.Fatalf("OnlineCount=%d after SessionLeaveEvent, want 0", got)
	}
}

// TestChat_DefaultChannelsBootstrap verifies the bootstrap path: a chat
// service initialized with DefaultChannels=[world,help,trade] writes all
// three channels to the repo and hydrates them into the in-memory
// channel index, ready for HandleListChannels / HandleSessionEnter
// hydration responses.
//
// Drives chat.NewTestService directly because Service.Init runs
// bootstrapDefaultChannels inline. Mirror of what Register's service kind
// instantiates when the process starts its services in production.
func TestChat_DefaultChannelsBootstrap(t *testing.T) {
	chatRepo := chattest.NewMock()
	defaults := []chat.DefaultChannelDef{
		{Slug: "world", Kind: chat.ChannelKindSystemAll, Topic: "World"},
		{Slug: "help", Kind: chat.ChannelKindSystemAll, Topic: "Help"},
		{Slug: "trade", Kind: chat.ChannelKindSystemAll, Topic: "Trade"},
	}
	svc := chat.NewTestService(t, chatRepo, defaults)

	for _, def := range defaults {
		// Verify in-memory hydration: ChannelIDBySlug must resolve.
		if _, ok := svc.ChannelIDBySlug(def.Slug); !ok {
			t.Errorf("default channel %q missing from in-memory bySlug map", def.Slug)
		}
		// Verify repo persistence: GetChannelBySlug must return a row
		// with the configured kind.
		got, err := chatRepo.GetChannelBySlug(context.Background(), def.Slug)
		if err != nil {
			t.Errorf("GetChannelBySlug(%q): %v", def.Slug, err)
			continue
		}
		if got.Kind != "system_all" {
			t.Errorf("channel %q kind=%q, want system_all", def.Slug, got.Kind)
		}
		if got.Topic != def.Topic {
			t.Errorf("channel %q topic=%q, want %q", def.Slug, got.Topic, def.Topic)
		}
	}

	// Re-run bootstrap (idempotency check): a second NewTestService
	// against the same repo should not duplicate channels.
	svc2 := chat.NewTestService(t, chatRepo, defaults)
	for _, def := range defaults {
		if _, ok := svc2.ChannelIDBySlug(def.Slug); !ok {
			t.Errorf("after re-bootstrap: %q missing", def.Slug)
		}
	}
	all, err := chatRepo.ListAllChannels(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != len(defaults) {
		t.Errorf("after re-bootstrap: ListAllChannels=%d, want %d (idempotency violated)", len(all), len(defaults))
	}
}
