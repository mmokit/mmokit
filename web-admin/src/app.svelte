<script lang="ts">
  import { onMount } from "svelte";
  import { auth } from "$lib/auth";
  import { sessionStore, clusterStore, paletteOpen, panelsStore, commandsStore, hasVerb } from "$lib/stores.svelte";
  import { route } from "$lib/router";
  import { stream } from "$lib/stream";
  import { apiGet } from "$lib/api";
  import type { AuthSession, ClusterInfo, PanelDef, CommandEntry } from "$lib/types";
  import PanelHost from "./components/PanelHost.svelte";
  import Login from "./routes/login.svelte";
  import ChangePassword from "./routes/change-password.svelte";
  import Cluster from "./routes/cluster.svelte";
  import Nodes from "./routes/nodes.svelte";
  import Players from "./routes/players.svelte";
  import Events from "./routes/events.svelte";
  import Audit from "./routes/audit.svelte";
  import Logs from "./routes/logs.svelte";
  import Settings from "./routes/settings.svelte";
  import Users from "./routes/users.svelte";
  import Tunables from "./routes/tunables.svelte";
  import Entities from "./routes/entities.svelte";
  import WorldEditor from "./routes/world-editor.svelte";
  import Sidebar from "./components/Sidebar.svelte";
  import TopBar from "./components/TopBar.svelte";
  import CommandPalette from "./components/CommandPalette.svelte";

  let path = $state("/cluster");
  let booting = $state(true);
  let loggedIn = $derived(sessionStore.value !== null);
  // A session opened with a one-time credential reaches nothing but the
  // password change (the server answers 403 elsewhere), so the dashboard
  // stays unmounted and nothing hydrates until it is done.
  let mustChangePassword = $derived(sessionStore.value?.mustChangePassword === true);

  $effect(() => {
    const off = route.subscribe((p: string) => (path = p));
    return off;
  });

  onMount(async () => {
    const s = await auth.session();
    sessionStore.set(s);
    if (s && !s.mustChangePassword) {
      hydrateCluster();
    }
    booting = false;
  });

  async function hydrateCluster() {
    try {
      const [c, panels, commands] = await Promise.all([
        apiGet<ClusterInfo>("/admin/api/cluster"),
        apiGet<PanelDef[]>("/admin/api/panels"),
        apiGet<CommandEntry[]>("/admin/api/commands"),
      ]);
      clusterStore.set(c);
      panelsStore.set(panels ?? []);
      // Capability probe for game-specific UI — see stores.svelte.ts::hasVerb.
      commandsStore.set(commands ?? []);
    } catch {
      // 401 etc. — auth gate redirects to login
    }
    // Subscribe to topics: cells (per-cell snapshots), alerts (invariant violations).
    // Each panel that needs live data subscribes itself; this keeps the global
    // stream alive while the user is logged in.
    stream.subscribe("cells", () => {
      // CellMap reads cellsStore directly via its own subscription.
    });
  }

  async function onLogin() {
    const s = await auth.session();
    sessionStore.set(s);
    if (s && !s.mustChangePassword) hydrateCluster();
  }

  function onPasswordChanged(s: AuthSession) {
    sessionStore.set(s);
    if (!s.mustChangePassword) hydrateCluster();
  }

  function onGlobalKey(e: KeyboardEvent) {
    // Cmd+K / Ctrl+K toggles palette unless the user is typing in an input.
    const target = e.target as HTMLElement | null;
    const editable = target && (
      target.tagName === "INPUT" ||
      target.tagName === "TEXTAREA" ||
      target.isContentEditable
    );
    if ((e.metaKey || e.ctrlKey) && (e.key === "k" || e.key === "K")) {
      e.preventDefault();
      paletteOpen.toggle();
      return;
    }
    if (e.key === "Escape" && paletteOpen.value && !editable) {
      paletteOpen.set(false);
    }
  }

</script>

<svelte:window onkeydown={onGlobalKey} />

{#if booting}
  <div class="h-full flex items-center justify-center gap-2 font-mono text-[11px] text-phosphor-300 tracking-[0.18em] uppercase">
    <span class="w-1.5 h-1.5 bg-phosphor-400 rounded-full breathe"></span>
    <span>establishing link</span>
  </div>
{:else if !loggedIn}
  <Login onLoggedIn={onLogin} />
{:else if mustChangePassword}
  <ChangePassword
    user={sessionStore.value?.user ?? ""}
    onChanged={onPasswordChanged}
    onSignedOut={() => sessionStore.set(null)}
  />
{:else}
  <div class="h-full flex">
    <Sidebar />
    <div class="grow flex flex-col min-w-0">
      <TopBar />
      <div class="grow overflow-auto">
        {#if path === "/cluster" || path === "/performance"}
          <Cluster />
        {:else if path === "/nodes" || path === "/hosts" || path === "/gateways"}
          <Nodes />
        {:else if path === "/players"}
          <Players />
        {:else if path === "/events"}
          <Events />
        {:else if path === "/audit"}
          <Audit />
        {:else if path === "/logs"}
          <Logs />
        {:else if path === "/users"}
          <Users />
        {:else if path === "/tunables"}
          <Tunables />
        {:else if path === "/entities"}
          <Entities />
        {:else if path === "/world-editor"}
          <!-- Backed by world.* verbs, which only a game that ships a
               hand-authored world manifest registers. Deep-linking here
               against a game that does not is a 404 in the API, so say so
               rather than rendering an editor whose every call fails. -->
          {#if hasVerb("world.list")}
            <WorldEditor />
          {:else}
            <div class="p-8 text-[var(--text-dim)] font-mono text-[12px]">
              World editor unavailable — this game registers no
              <code class="text-phosphor-300">world.*</code> commands.
            </div>
          {/if}
        {:else if path === "/settings"}
          <Settings />
        {:else if path.startsWith("/panel/")}
          {@const id = path.slice("/panel/".length)}
          {@const def = (panelsStore.value ?? []).find((p) => p.id === id)}
          {#if def}
            <PanelHost panel={def} />
          {:else}
            <div class="p-8 text-[var(--text-dim)] font-mono text-[12px]">
              Panel <code class="text-phosphor-300">{id}</code> not registered.
            </div>
          {/if}
        {:else}
          <div class="p-8 text-slate-500">
            Panel <code>{path}</code> — not yet implemented.
          </div>
        {/if}
      </div>
    </div>
    <CommandPalette
      open={paletteOpen.value}
      onClose={() => paletteOpen.set(false)}
    />
  </div>
{/if}
