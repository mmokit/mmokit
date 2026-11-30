import type {
  CellInfo,
  HostInfo,
  GatewayInfo,
  ClusterInfo,
  CommitEvent,
  PlayerInfo,
  AuthSession,
  PanelDef,
  MetricsSample,
  CommandEntry,
} from "./types";
import { PAGE_REQUIREMENTS, permits } from "./access";

// A reactive holder backed by Svelte 5 $state. Use directly: cellsStore.value.
//
// Pattern: each topic owns one store. The Cluster page subscribes via
// stream.subscribe(topic, (data) => cellsStore.set(data)) at mount, and
// unsubscribes via the returned destructor in onDestroy.
class Store<T> {
  #value = $state<T | null>(null);
  get value(): T | null {
    return this.#value;
  }
  set(v: T | null): void {
    this.#value = v;
  }
  clear(): void {
    this.#value = null;
  }
}

export const sessionStore = new Store<AuthSession>();
export const cellsStore = new Store<CellInfo[]>();
export const hostsStore = new Store<HostInfo[]>();
export const gatewaysStore = new Store<GatewayInfo[]>();
export const playersStore = new Store<PlayerInfo[]>();
export const eventsStore = new Store<CommitEvent[]>();
export const alertsStore = new Store<CommitEvent[]>();
export const clusterStore = new Store<ClusterInfo>();
export const panelsStore = new Store<PanelDef[]>();
// Every command verb the connected cluster has registered, fetched once at
// boot. Used to hide UI whose backing verbs this game does not register —
// see hasVerb.
export const commandsStore = new Store<CommandEntry[]>();

// hasVerb reports whether `verb` is in the command catalog: the connected
// cluster registered it and the operator's grants allow invoking it (the
// server lists only those).
//
// The server still enforces the command's Capability on every invoke. This
// exists so the SPA does not offer a control that would fail with "unknown
// verb" or 403 — the admin dashboard ships with the framework and is mounted
// by every game, but some of its panels are backed by verbs only one game
// registers.
export function hasVerb(verb: string): boolean {
  const cmds = commandsStore.value;
  // Before the fetch resolves the answer is unknown; report false so a panel
  // flickers in rather than 404-ing out.
  if (cmds === null) return false;
  return cmds.some((c) => c.verb === verb);
}

// canOpen reports whether the signed-in operator may open the built-in page
// at path (see PAGE_REQUIREMENTS). A path with no entry is not gated here.
export function canOpen(path: string): boolean {
  const req = PAGE_REQUIREMENTS[path];
  if (!req) return true;
  // commandsStore.value is read so a caller's $derived tracks the catalog.
  void commandsStore.value;
  return permits(req, sessionStore.value, hasVerb);
}

// canRead / canStream report whether the session may read an area or stream
// a topic.
export function canRead(area: string): boolean {
  return sessionStore.value?.reads?.includes(area) ?? false;
}
export function canStream(topic: string): boolean {
  return sessionStore.value?.topics?.includes(topic) ?? false;
}

// alerts: push-only ring of recent invariant violations / important commits.
export function pushAlert(e: CommitEvent): void {
  const cur = alertsStore.value ?? [];
  const next = [e, ...cur].slice(0, 50);
  alertsStore.set(next);
}

// METRICS_HISTORY_LEN is the per-cell sample budget. At ~4Hz from the cells
// SSE topic, 60 samples covers ~15 seconds — enough for a useful sparkline
// without holding huge arrays. A page reload starts fresh.
export const METRICS_HISTORY_LEN = 60;

// metricsHistory is a per-cell ring buffer of MetricsSample. Pushes wrap
// at METRICS_HISTORY_LEN. Reactive: callers can read .value and re-render
// when it changes.
class MetricsHistory {
  #map = $state<Record<string, MetricsSample[]>>({});
  get value(): Record<string, MetricsSample[]> {
    return this.#map;
  }
  push(cellId: string, sample: MetricsSample): void {
    const cur = this.#map[cellId] ?? [];
    const next = cur.length < METRICS_HISTORY_LEN
      ? [...cur, sample]
      : [...cur.slice(1), sample];
    this.#map = { ...this.#map, [cellId]: next };
  }
  clear(): void {
    this.#map = {};
  }
}

export const metricsHistoryStore = new MetricsHistory();

class Palette {
  #open = $state(false);
  get value(): boolean {
    return this.#open;
  }
  set(v: boolean): void {
    this.#open = v;
  }
  toggle(): void {
    this.#open = !this.#open;
  }
}

export const paletteOpen = new Palette();

// PendingNav is a one-shot signal from the command palette to a route:
// "you've just been navigated to, please select / pre-fill X." Each route
// consumes the signal in an $effect on mount and clears it. Keeps the
// palette decoupled from route-internal selection state.
export type PendingNav =
  | { kind: "cell"; id: string }
  | { kind: "node"; id: string }
  | { kind: "player"; username: string };

class PendingNavStore {
  #target = $state<PendingNav | null>(null);
  get value(): PendingNav | null {
    return this.#target;
  }
  set(v: PendingNav | null): void {
    this.#target = v;
  }
  // consume returns the current value AND clears it atomically. Used by the
  // target route once it has applied the selection so a back-then-forward
  // doesn't reapply.
  consume(): PendingNav | null {
    const v = this.#target;
    this.#target = null;
    return v;
  }
}

export const pendingNav = new PendingNavStore();
