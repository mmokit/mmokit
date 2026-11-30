package main

import (
	"context"
	"log"

	"github.com/mmokit/mmokit"
	"github.com/mmokit/mmokit/ext/admin"
	"github.com/mmokit/mmokit/ext/auth"
	"github.com/mmokit/mmokit/ext/chat"
	"github.com/mmokit/mmokit/ext/postgres"

	"github.com/mmokit/mmokit/examples/4node-basic/services/echo"
)

func main() {
	process := mmokit.New(mmokit.Config{
		Name:             "basic",
		InvariantMode:    mmokit.InvariantPanic,
		StrictNetIDIndex: true,
		CellsX:           CellsX,
		CellsY:           CellsY,
		CellSize:         CellSize,
		TickRate:         TickRate,
		AoIRadius:        AoIRadius,
	})

	process.OnResolveSpawn(func(s *mmokit.PlayerSession) mmokit.Location {
		return mmokit.Location{X: CellSize * 0.85, Y: CellSize * 0.85}
	})

	process.OnConsoleReady(func(p *mmokit.Process, console *mmokit.Console) {
		if err := registerBotCommands(p, console.Registry()); err != nil {
			log.Printf("4node-basic: failed to register bot commands: %v", err)
		}
	})

	// The optional modules this game links: a Postgres store opened from
	// --postgres-url, the admin dashboard, player auth and chat.
	postgres.Register(process)
	admin.Register(process)

	if err := auth.Register(process, auth.DefaultServiceOpts()); err != nil {
		log.Fatalf("4node-basic: auth.Register: %v", err)
	}

	if err := chat.Register(process, chatOpts()); err != nil {
		log.Fatalf("4node-basic: chat.Register: %v", err)
	}

	mmokit.RegisterKind[PlayerComponents](process, KindPlayer, "Player")
	mmokit.RegisterKind[BotComponents](process, KindBot, "Bot")

	if err := admin.RegisterPanel(process, admin.PanelDef{
		ID:       "bots",
		Label:    "Bots",
		Icon:     "Bot",
		Group:    "Game",
		Topics:   []string{"bots"},
		Commands: []string{"bot.spawn", "bot.clear", "bot.list"},
	}); err != nil {
		log.Fatalf("4node-basic: register bots panel: %v", err)
	}

	process.OnPlayerJoin(func(session *mmokit.PlayerSession, stage *mmokit.Stage) {
		if err := mmokit.GrantDebug(process, session, "topology"); err != nil {
			log.Printf("4node-basic: auto-grant topology for %s: %v", session.Username, err)
		}
		stage.SpawnPlayer(session,
			mmokit.EntityKind{Type: KindPlayer},
			mmokit.Collider{Radius: PlayerRadius},
			PlayerName{Name: session.Username},
			mmokit.MoveTarget{},
			DefaultTint,
		)
	})

	if err := process.RegisterService(echo.Kind); err != nil {
		log.Fatalf("4node-basic: register echo service: %v", err)
	}
	// Unconditional, and deliberately not gated on RoleService: the typed-op
	// registry is what --dump-schema emits and what the generated SDKs are
	// byte-compared against, so a process that does not host echo still has to
	// declare echo's three ops.
	echo.RegisterTypedOps(process)

	addGameSystems(process)

	log.Printf("4node-basic: grid %dx%d cells, cell size %.0f, AoI %.0f", CellsX, CellsY, CellSize, AoIRadius)

	botsCtx, botsCancel := context.WithCancel(context.Background())
	defer botsCancel()
	startBotsPublisher(botsCtx, process)

	process.Start()
}

// chatOpts is the chat configuration main registers: three server-wide
// channels. TestChatRoundTrip registers the same configuration over an
// in-memory repository.
func chatOpts() chat.ServiceOpts {
	return chat.ServiceOpts{
		DefaultChannels: []chat.DefaultChannelDef{
			{Slug: "world", Kind: chat.ChannelKindSystemAll, Topic: "World chat"},
			{Slug: "help", Kind: chat.ChannelKindSystemAll, Topic: "Help chat. Be patient."},
			{Slug: "trade", Kind: chat.ChannelKindSystemAll, Topic: "Trade chat."},
		},
	}
}

// addGameSystems registers every cell system in tick order. main and
// TestFourNodeBasicSystemsList both call it, so the test pins the system list
// the binary actually runs.
func addGameSystems(process *mmokit.Process) {
	process.AddSystem(mmokit.NewClickToMoveSystem())
	process.AddSystem(mmokit.NewPhysicsSystem())
	process.AddSystem(mmokit.NewSpatialSystem())
	process.AddSystem(mmokit.NewDebugBroadcaster())
	process.AddSystem(mmokit.NewSystem(&BotSystem{}))
	process.AddSystem(mmokit.NewSystem(&TintSystem{}))
	process.AddSystem(mmokit.NewNetworkSystem())
}
