// One global multiplexed EventSource. Every panel that wants live data calls
// stream.subscribe(topic, handler); the lib shares one HTTP connection and
// reopens it (with the merged topic set) on subscribe / unsubscribe.

//
// The server refuses the whole stream (403) when any requested topic is one
// the operator may not read, and an EventSource cannot see that status, so
// only topics in the session's permitted set (setPermittedTopics) go on the
// URL; a subscription to any other topic stays registered but silent.

type Handler = (msg: unknown) => void;

// SESSION_ENDED is the event the server sends before it closes a stream
// whose session was revoked, signed out or expired (pkg/admin
// sessionEndedEvent).
export const SESSION_ENDED = "session-ended";

const subs = new Map<string, Set<Handler>>();
let es: EventSource | null = null;
let reopenTimer: ReturnType<typeof setTimeout> | null = null;
let backoffMs = 200;
// null until a session is known: nothing is streamed.
let permitted: Set<string> | null = null;
let sessionEndedHandler: (() => void) | null = null;

function topicsList(): string[] {
  return [...subs.keys()].filter(
    (t) => (subs.get(t)?.size ?? 0) > 0 && (permitted?.has(t) ?? false),
  );
}

function reopen(): void {
  if (es) {
    es.close();
    es = null;
  }
  const topics = topicsList();
  if (topics.length === 0) {
    return;
  }
  const url = `/admin/api/stream?topics=${encodeURIComponent(topics.join(","))}`;
  const next = new EventSource(url);
  es = next;

  // Server sends `event: <topic>\ndata: <json>\n\n` so we attach one
  // listener per known topic; new topics added later trigger another reopen.
  for (const t of topics) {
    next.addEventListener(t, (evt) => {
      let data: unknown;
      try {
        data = JSON.parse((evt as MessageEvent).data);
      } catch {
        return;
      }
      const set = subs.get(t);
      if (!set) return;
      for (const h of set) h(data);
    });
  }

  // The session is gone: stop for good (a reconnect would only be refused)
  // and let the app return to the sign-in page.
  next.addEventListener(SESSION_ENDED, () => {
    next.close();
    if (es === next) es = null;
    permitted = null;
    sessionEndedHandler?.();
  });

  next.onopen = () => {
    backoffMs = 200; // reset on success
  };
  next.onerror = () => {
    next.close();
    es = null;
    if (topicsList().length === 0) return;
    if (reopenTimer) return;
    const delay = Math.min(backoffMs, 5000) + Math.floor(Math.random() * 100);
    reopenTimer = setTimeout(() => {
      reopenTimer = null;
      backoffMs = Math.min(backoffMs * 2, 5000);
      reopen();
    }, delay);
  };
}

function ensureOpen(): void {
  if (!es && topicsList().length > 0) reopen();
}

export const stream = {
  // setPermittedTopics sets the topics the session may stream (the session
  // response's `topics`); null stops streaming. Reopens with the new set.
  setPermittedTopics(topics: string[] | null): void {
    const before = topicsList().sort().join(",");
    permitted = topics === null ? null : new Set(topics);
    if (topicsList().sort().join(",") !== before || !es) reopen();
  },

  // onSessionEnded registers the callback run when the server ends the
  // stream because the session ended.
  onSessionEnded(handler: (() => void) | null): void {
    sessionEndedHandler = handler;
  },

  subscribe(topic: string, handler: Handler): () => void {
    const beforeTopics = topicsList().sort().join(",");
    let set = subs.get(topic);
    if (!set) {
      set = new Set();
      subs.set(topic, set);
    }
    set.add(handler);
    const afterTopics = topicsList().sort().join(",");
    if (beforeTopics !== afterTopics) reopen();
    else ensureOpen();
    return () => {
      const s = subs.get(topic);
      if (!s) return;
      s.delete(handler);
      if (s.size === 0) {
        subs.delete(topic);
        const remaining = topicsList();
        if (remaining.length === 0) {
          es?.close();
          es = null;
        } else {
          reopen();
        }
      }
    };
  },

  // Close the stream and clear subscriptions and the permitted set (sign
  // out, session end, tests).
  reset(): void {
    es?.close();
    es = null;
    subs.clear();
    permitted = null;
    if (reopenTimer) {
      clearTimeout(reopenTimer);
      reopenTimer = null;
    }
    backoffMs = 200;
  },
};
