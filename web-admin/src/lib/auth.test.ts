import { describe, it, expect, beforeEach, vi } from "vitest";
import { auth } from "./auth";

describe("auth", () => {
  beforeEach(() => vi.restoreAllMocks());

  it("login posts credentials and returns session", async () => {
    const fetchMock = vi.fn(async () =>
      new Response(
        JSON.stringify({ user: "josh", grants: ["*.*"], expiresAt: "2099-01-01T00:00:00Z" }),
        { status: 200, headers: { "content-type": "application/json" } },
      ),
    );
    vi.stubGlobal("fetch", fetchMock);
    const sess = await auth.login("josh", "secret");
    expect(sess.user).toBe("josh");
    const calls = fetchMock.mock.calls as unknown as Array<[string, RequestInit | undefined]>;
    expect(JSON.parse(calls[0][1]?.body as string)).toEqual({ username: "josh", password: "secret" });
  });

  it("session() returns null on 401", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () =>
        new Response(JSON.stringify({ error: "no session" }), {
          status: 401,
          headers: { "content-type": "application/json" },
        }),
      ),
    );
    expect(await auth.session()).toBeNull();
  });

  it("changePassword posts the self-service verb, then signs back in", async () => {
    const replies: Array<[number, unknown]> = [
      [200, { ok: true, result: { username: "admin" }, traceId: "t" }],
      [200, { ok: true }],
      [200, { user: "admin", grants: ["*.*"], expiresAt: "2099-01-01T00:00:00Z", mustChangePassword: false }],
    ];
    const fetchMock = vi.fn(async () => {
      const [status, body] = replies.shift()!;
      return new Response(JSON.stringify(body), {
        status,
        headers: { "content-type": "application/json" },
      });
    });
    vi.stubGlobal("fetch", fetchMock);
    const sess = await auth.changePassword("admin", "one-time", "a new long password");
    expect(sess.mustChangePassword).toBe(false);
    const calls = fetchMock.mock.calls as unknown as Array<[string, RequestInit | undefined]>;
    expect(calls.map((c) => c[0])).toEqual([
      "/admin/api/commands/admin.self.password",
      "/admin/api/auth/logout",
      "/admin/api/auth/login",
    ]);
    expect(JSON.parse(calls[0][1]?.body as string)).toEqual({ Current: "one-time", New: "a new long password" });
    expect(JSON.parse(calls[2][1]?.body as string)).toEqual({ username: "admin", password: "a new long password" });
  });

  it("changePassword signs back in although the change already ended the session", async () => {
    // ext/admin revokes every session of an operator whose password changed,
    // the caller's own included, so the logout that follows answers 401.
    const replies: Array<[number, unknown]> = [
      [200, { ok: true, result: { username: "admin" }, traceId: "t" }],
      [401, { error: "invalid or expired session" }],
      [200, { user: "admin", grants: ["*.*"], expiresAt: "2099-01-01T00:00:00Z", mustChangePassword: false }],
    ];
    const fetchMock = vi.fn(async () => {
      const [status, body] = replies.shift()!;
      return new Response(JSON.stringify(body), {
        status,
        headers: { "content-type": "application/json" },
      });
    });
    vi.stubGlobal("fetch", fetchMock);
    const sess = await auth.changePassword("admin", "old long password", "a new long password");
    expect(sess.user).toBe("admin");
    expect(fetchMock).toHaveBeenCalledTimes(3);
  });

  it("changePassword surfaces a refused change and does not sign out", async () => {
    const fetchMock = vi.fn(async () =>
      new Response(JSON.stringify({ ok: false, error: "admin.self.password: current password is incorrect" }), {
        status: 409,
        headers: { "content-type": "application/json" },
      }),
    );
    vi.stubGlobal("fetch", fetchMock);
    await expect(auth.changePassword("admin", "wrong", "a new long password")).rejects.toThrow(/current password is incorrect/);
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });
});
