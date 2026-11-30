// What each built-in dashboard page draws on, so the app can hide a page the
// signed-in operator would be refused. The server enforces every read,
// topic and verb; this only keeps the dashboard from offering a page whose
// data answers 403. The session response lists the operator's readable
// areas and topics (pkg/admin sessionAccess), so nothing here matches
// grant patterns; verbs come from the command catalog, which the server
// already filters to what the operator may invoke.

import type { AuthSession } from "./types";

export type Requirement = {
  // A read area: the page needs admin.read.<read>.
  read?: string;
  // A stream topic: the page needs admin.stream.<topic>.
  topic?: string;
  // A cmdsys verb the page is built on.
  verb?: string;
};

export const PAGE_REQUIREMENTS: Record<string, Requirement> = {
  "/cluster": { topic: "cells" },
  "/performance": { topic: "cells" },
  "/nodes": { read: "hosts" },
  "/hosts": { read: "hosts" },
  "/gateways": { read: "gateways" },
  "/tunables": { verb: "tune.list" },
  "/entities": { verb: "entity.list" },
  "/players": { read: "players" },
  "/events": { read: "events" },
  "/audit": { read: "audit" },
  "/logs": { read: "logs" },
  "/users": { verb: "admin.operator.list" },
  "/world-editor": { verb: "world.list" },
  "/settings": {},
};

// permits reports whether session meets req. hasVerb answers for the
// command catalog.
export function permits(
  req: Requirement,
  session: Pick<AuthSession, "reads" | "topics"> | null,
  hasVerb: (verb: string) => boolean,
): boolean {
  if (!session) return false;
  if (req.read !== undefined && !(session.reads ?? []).includes(req.read)) return false;
  if (req.topic !== undefined && !(session.topics ?? []).includes(req.topic)) return false;
  if (req.verb !== undefined && !hasVerb(req.verb)) return false;
  return true;
}

// requiredGrant names the grant req needs, for the "no access" message.
export function requiredGrant(req: Requirement): string {
  if (req.read !== undefined) return `admin.read.${req.read}`;
  if (req.topic !== undefined) return `admin.stream.${req.topic}`;
  if (req.verb !== undefined) return `the ${req.verb} command's grant`;
  return "";
}
