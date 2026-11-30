package main

import (
	"context"
	"flag"
	"log"
	"os"
	"time"

	"github.com/mmokit/mmokit"
	"github.com/mmokit/mmokit/examples/space/internal/game"
	gamecommands "github.com/mmokit/mmokit/examples/space/internal/game/commands"
	"github.com/mmokit/mmokit/examples/space/internal/marketplace"
	"github.com/mmokit/mmokit/examples/space/internal/orderbook"
	gamepersist "github.com/mmokit/mmokit/examples/space/internal/persist"
	gamepg "github.com/mmokit/mmokit/examples/space/internal/persist/postgres"
	"github.com/mmokit/mmokit/examples/space/internal/world/jsonrepo"
	"github.com/mmokit/mmokit/ext/admin"
	"github.com/mmokit/mmokit/ext/auth"
	"github.com/mmokit/mmokit/ext/postgres"
	"github.com/mmokit/mmokit/pkg/coords"
)

func main() {
	platformCfg := mmokit.DefaultEngineConfig()
	connMgr := mmokit.NewConnManager()

	// The engine's startHTTPListener owns /ws and /auth on any gateway-role
	// process; /metrics is on the admin listener. The web client is no longer embedded — it is
	// built into examples/space/web/dist and served by a separate static host (see
	// the root justfile's `web-serve` target). UDP is started separately
	// below — different protocol, same ConnManager.
	// Engine-default typed events (Pong, DebugInfo, WorldDelta,
	// PlayerEntityAssigned, CellChange, ServerConfig) are auto-registered
	// by mmokit.New from cfg.Name. Game-specific events are registered by
	// GameSetup via game.RegisterServerEvents below. Client→server typed
	// inputs are registered via mmokit.HandleClient[T] in input_handlers.go
	// and exposed through the ClientInputTypes schema; engine-default
	// HandleClient[Ping] is installed by universe.New.
	coordCfg := mmokit.Config{
		Name:        "space",
		TickRate:    platformCfg.TickRate,
		ConnManager: connMgr,
	}
	// Relative to the process's working directory, which for `just run` is this
	// example's own directory. jsonrepo.LoadAll MkdirAll's this path, so a wrong
	// default does not error — it silently creates an empty manifest directory
	// wherever the binary happened to start. The example's justfile passes an
	// absolute --world-dir so running from anywhere else still finds the real one.
	worldDir := flag.String("world-dir", "world", "directory containing world manifest JSON files")
	coordCfg.BindFlags()
	flag.Parse()

	// Load the hand-authored world manifest. Empty manifests are fine —
	// jsonrepo.LoadAll creates the directory if missing and returns a
	// snapshot with empty slices, so dev iteration starts from zero.
	worldRepo := jsonrepo.New(*worldDir)
	worldSnap, err := worldRepo.LoadAll()
	if err != nil {
		log.Fatalf("load world manifest from %s: %v", *worldDir, err)
	}
	log.Printf("world: loaded stations=%d pois=%d dungeons=%d belts=%d decorations=%d regions=%d",
		len(worldSnap.Stations.Stations),
		len(worldSnap.POIs.POIs),
		len(worldSnap.Dungeons.Dungeons),
		len(worldSnap.Belts.Belts),
		len(worldSnap.Decorations.Decorations),
		len(worldSnap.Regions.Regions),
	)

	// Parse roles upfront so init decisions (Postgres, marketplace) can branch
	// on them before Process.Build runs.
	roles, err := mmokit.ParseRoles(coordCfg.Mode)
	if err != nil {
		log.Fatalf("invalid --mode: %v", err)
	}

	// Create logger with desired categories enabled by default.
	// Toggle interactively at runtime via the server console.
	gameLog := mmokit.NewLogger(
		game.CatPlayerConnect,
		game.CatPlayerSpawn,
		game.CatCombatHit,
		game.CatCombatKill,
		game.CatEconomyMining,
		game.CatEconomyBank,
		game.CatPlayerDock,
		game.CatEconomyLoot,
		game.CatEconomyMarket,
		game.CatWorldTransfer,
	)
	gameLog.RegisterCategories(game.GameCategories...)

	// Two gates split game-side init by what each role actually needs:
	//
	//   needsGameConfig — open Postgres and load gameCfg (for grid dims +
	//   system tuning constants). Runs for any process that isn't a pure
	//   standalone gateway. Pure coordinator needs gameCfg to enumerate the
	//   cell grid via AssignmentEngine; hosts need it for systems.
	//
	//   needsGameState  — load playerDB + wire opRouter + marketplace +
	//   register the world factory and systems via game.GameSetup. Runs
	//   for processes that actually host cells (RoleHost — in-process or
	//   remote).
	//
	// Pure standalone gateway skips both — it terminates WebSockets, routes
	// via cached topology, and never touches Postgres. Note: RoleService
	// also disqualifies as "pure gateway" because services like auth need
	// DB access — a `--mode=gateway,service` process MUST open Postgres
	// or the auth service kind fails to start.
	isPureGateway := roles.Has(mmokit.RoleGateway) &&
		!roles.Has(mmokit.RoleCoordinator) &&
		!roles.Has(mmokit.RoleHost) &&
		!roles.Has(mmokit.RoleService)
	needsGameConfig := !isPureGateway
	needsGameState := roles.Has(mmokit.RoleHost)

	coordCfg.Logger = gameLog

	// State declared up front so closures below can capture them.
	// Nil/zero in pure-gateway mode — guarded by the needs* flags.
	var playerDB *game.PlayerRepo
	var opRouter *mmokit.OpRouter
	var playerSessions *mmokit.PlayerSessions
	var gameCfg game.GameConfig
	var configRepo gamepersist.ConfigRepository
	var marketSvc *marketplace.Settlement
	var store *postgres.Store
	var gameStore *gamepg.Store

	if needsGameConfig {
		// Precedence: --postgres-url (bound by coordCfg.BindFlags), then the
		// POSTGRES_URL env var, then the local docker-compose default.
		//
		// The flag arm is not decoration. BindFlags registers --postgres-url
		// regardless, so before this existed the flag was accepted and then
		// silently discarded — `just client-sdk examples/space` passes it, and
		// so does anyone who reads --help.
		postgresURL := coordCfg.PostgresURL
		if postgresURL == "" {
			postgresURL = os.Getenv("POSTGRES_URL")
		}
		if postgresURL == "" {
			postgresURL = "postgres://mmo:mmo@localhost:5432/mmo_space?sslmode=disable"
		}
		var err error
		store, err = postgres.Open(context.Background(), postgresURL,
			mmokit.MigrationSource{FS: auth.MigrationsFS(), Root: ".", Label: "auth"},
			mmokit.MigrationSource{FS: gamepg.MigrationsFS(), Root: gamepg.MigrationsRoot, Label: gamepg.MigrationsLabel},
		)
		if err != nil {
			log.Fatalf("failed to open postgres (%s): %v", postgresURL, err)
		}
		defer store.Close()
		log.Printf("postgres connected at %s", postgresURL)

		// Game-side repositories share the engine's pool. The engine Store
		// owns the pool lifecycle (Close); gamepg.Store is just a typed
		// accessor wrapper.
		gameStore = gamepg.New(store.Pool())

		// Hand the pre-opened store to the engine so services-framework kinds
		// (auth, future) can access it via service.Context.DB without
		// re-opening Postgres.
		coordCfg.DBStore = store

		configRepo = gameStore.Config()

		// Load game config (uses defaults if not found). Every role that isn't
		// a pure standalone gateway needs it — pure coordinator for grid dims,
		// host/node for system tuning constants.
		gameCfg, err = game.LoadConfig(context.Background(), configRepo)
		if err != nil {
			log.Fatalf("failed to load game config: %v", err)
		}
		log.Println("game config loaded")

		coordCfg.CellsX = gameCfg.MeshCellsX
		coordCfg.CellsY = gameCfg.MeshCellsY
	}

	// Declared here, assigned after the config is complete: the marketplace
	// notification closures below capture it to name the registry their typed
	// event frames are keyed against, and the dynamic-cells topology callback
	// captures it too. Neither runs before New returns.
	var coordinator *mmokit.Process

	if needsGameState {
		playerRepo := postgres.NewPlayerRepo(store.Pool())
		marketRepo := gameStore.Market()
		playerStateRepo := gameStore.PlayerState()

		playerDB = game.NewPlayerRepo(store.Pool(), playerRepo, playerStateRepo, gameLog)
		if err := playerDB.LoadAll(context.Background()); err != nil {
			log.Fatalf("failed to load player data: %v", err)
		}

		playerSessions = mmokit.NewPlayerSessions()
		opRouter = mmokit.NewOpRouter(connMgr, playerSessions)

		// Marketplace service. Its two notification closures build typed-event
		// frames, which name a registry, so they capture `coordinator`.
		marketCfg := orderbook.Config{
			TaxPct:      gameCfg.MarketTaxPct,
			OrderExpiry: int64(gameCfg.MarketOrderExpiry * 3600),
			MinPrice:    gameCfg.MarketMinPrice,
			MaxOrders:   gameCfg.MarketMaxOrders,
		}
		obSvc := orderbook.NewService(marketCfg)
		marketSvc = marketplace.NewSettlement(
			obSvc,
			marketplace.BankOps{
				GetBankBalance: playerDB.GetBankBalance,
				ModifyBank:     playerDB.ModifyBank,
				GetCurrency:    playerDB.GetCurrency,
				ModifyCurrency: playerDB.ModifyCurrency,
				MarkDirty:      playerDB.MarkDirty,
				SendBankUpdate: func(username string) {
					connID := opRouter.ConnIDForUsername(username)
					if connID == 0 {
						return
					}
					pdata := playerDB.Get(username)
					if pdata == nil {
						return
					}
					var items []game.InventoryItem
					for id, qty := range pdata.Bank {
						if qty > 0 {
							items = append(items, game.InventoryItem{ItemID: id, Quantity: qty})
						}
					}
					var cargoItems []game.InventoryItem
					for id, qty := range pdata.Cargo {
						if qty > 0 {
							cargoItems = append(cargoItems, game.InventoryItem{ItemID: id, Quantity: qty})
						}
					}
					var currencies []game.CurrencyBalance
					for curID, bal := range pdata.Currencies {
						if bal != 0 {
							currencies = append(currencies, game.CurrencyBalance{CurrencyID: curID, Balance: bal})
						}
					}
					connMgr.SendReliable(connID, mmokit.BuildTypedEventFrame(coordinator, &game.BankContents{
						Items:        items,
						TotalMass:    pdata.BankTotalMass(),
						MaxMass:      gameCfg.BankMaxMass,
						CargoItems:   cargoItems,
						CargoMass:    pdata.CargoTotalMass(),
						MaxCargoMass: gameCfg.MaxCargo,
						Currencies:   currencies,
					}))
				},
			},
			marketCfg,
			gameCfg.SettlementCurrencyID,
			gameLog,
			marketRepo,
			func(username string, msg *marketplace.MarketTradeNotification) {
				connID := opRouter.ConnIDForUsername(username)
				if connID == 0 {
					return
				}
				connMgr.SendReliable(connID, mmokit.BuildTypedEventFrame(coordinator, msg))
			},
		)
		if err := marketSvc.LoadAll(context.Background()); err != nil {
			log.Fatalf("failed to load marketplace data: %v", err)
		}
	}

	// Wire dynamic-cells topology-change broadcast before constructing the
	// coordinator so the callback pointer is set before splits/merges can
	// fire. The callback captures `coordinator` by closure and nil-checks
	// in case something triggers it before New returns.
	if coordCfg.DynamicPartitioning == nil {
		coordCfg.DynamicPartitioning = mmokit.DefaultPartitionConfig()
	}
	// Topology refresh after split/merge is handled reactively by the
	// mmokit.NewDebugBroadcaster system (added in GameSetup) — it
	// recomputes per-player debug payload hashes each tick and re-sends
	// when the topology view changes. No explicit OnTopologyChanged
	// callback needed.
	coordCfg.OpRouter = opRouter

	coordinator = mmokit.New(coordCfg)

	// After New, not before: the five marketplace ops register on the
	// process's own typed-op registry, which does not exist until now.
	// Unconditional for the same reason GameProtocol is — marketSvc is nil on
	// a process that does not host the marketplace, and the handlers tolerate
	// that; what matters is that the op TYPES are in every process's schema.
	marketplace.RegisterHandlers(coordinator, marketSvc, 1)

	// Game admin commands register on every process that has a console
	// (coordinator, host, node) so operators can dispatch from any pane.
	// RoutePlayerOwner handlers (tp, damage, etc.) resolve to the owning
	// host at dispatch time; RouteLocal handlers that need a local world
	// guard with resolver.AnyLocalWorld(). Handlers that dereference
	// playerDB (player.list, player.info) check for nil — pure-coordinator
	// panes have no playerDB so those return an unavailable error instead
	// of panicking. World-bound builtins (config, entity) still need a
	// live cell and are skipped on pure-coordinator.
	if needsGameConfig {
		coordinator.OnConsoleReady(func(p *mmokit.Process, console *mmokit.Console) {
			if err := gamecommands.RegisterAll(console.Registry(), p, playerDB, &gameCfg, worldRepo, worldSnap); err != nil {
				log.Printf("console: failed to register game commands: %v", err)
			}
		})
	}

	if needsGameState {
		mmokit.AddState(coordinator, game.NewGameWorldStateFactory(&gameCfg, playerDB, playerSessions, worldRepo, worldSnap))
	}

	if playerDB != nil {
		coordinator.SetHasPlayerDB(true)
		coordinator.SetPlayerDataLocator(playerDB.Locator())
	}

	// Unconditional, and deliberately not gated on RoleHost: this is the
	// client-visible contract, and a gateway — the process clients actually
	// connect to — must report the same one a host does. Gating it made
	// `--dump-schema --mode=gateway` emit 0 of 12 entities and 5 of 12 ops.
	game.GameProtocol(coordinator)

	if needsGameState {
		game.GameSystems(coordinator)
		game.InitDropTables()

		coordinator.OnResolveSpawn(func(s *mmokit.PlayerSession) coords.Location {
			pdata := playerDB.Get(s.Username)
			if pdata != nil && pdata.HasSave {
				return coords.Location{
					X: float32(pdata.CellX)*coordinator.CellSize() + pdata.X,
					Y: float32(pdata.CellY)*coordinator.CellSize() + pdata.Y,
					// Facing + Tag not yet persisted; leave zero.
				}
			}
			// New player (no saved location). Spawn 30 units east of the
			// first trade station from the world manifest — well outside
			// DockRange (8u from surface) so the player sees the station
			// and decides to dock instead of being auto-pulled. Falls
			// back to (8100, 8100) inside the configured StationCell when
			// the manifest carries no stations (smoke/test paths that
			// boot against a totally empty world dir).
			if len(worldSnap.Stations.Stations) > 0 {
				st := worldSnap.Stations.Stations[0]
				return coords.Location{X: st.WorldPos[0] + 30, Y: st.WorldPos[1]}
			}
			return coords.Location{
				X: float32(gameCfg.StationCell.CellX)*coordinator.CellSize() + 8100 + 30,
				Y: float32(gameCfg.StationCell.CellY)*coordinator.CellSize() + 8100,
			}
		})
	}

	ctx := context.Background()

	if needsGameState {
		// Start operation router
		go opRouter.Run(ctx)

		// Periodic marketplace order expiry
		go func() {
			ticker := time.NewTicker(60 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					marketSvc.ExpireOrders()
				}
			}
		}()
	}

	if err := auth.Register(coordinator, auth.DefaultServiceOpts()); err != nil {
		log.Fatalf("auth.Register: %v", err)
	}
	// The admin dashboard is the optional ext/admin module; it needs the
	// Store opened above and must be linked before Build decides whether
	// to serve it.
	admin.Register(coordinator)

	// Build coordinator first so its routes and the scrape token are ready
	// before the listeners start.
	coordinator.Build()

	// Client listeners — HTTP (/ws, /auth) AND the UDP game protocol
	// — are engine-owned: startHTTPListener + startUDPListener run inside
	// coordinator.Start below, gated on the Gateway role. No manual wiring here.

	// Blocks: runs console + handles signals + shuts down nodes
	coordinator.Start(ctx)

	// Post-shutdown cleanup — flush the player dirty set synchronously
	// so the final tick's state lands in storage before we exit.
	if needsGameState && playerDB != nil {
		if n, err := playerDB.FlushDirty(context.Background()); err != nil {
			log.Printf("shutdown: flush error: %v", err)
		} else {
			log.Printf("shutdown: flushed %d players", n)
		}
	}
	log.Println("shutdown complete")
}
