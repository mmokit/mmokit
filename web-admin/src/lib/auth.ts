import { apiGet, apiPost, ApiError } from "./api";
import type { AuthSession } from "./types";

// The 403 reason the server gives a must-change-password session for every
// route but the password change (ext/admin errPasswordChangeRequired).
export const PASSWORD_CHANGE_REQUIRED = "password change required";

// The self-service password verb (ext/admin selfPasswordVerb). Any operator
// may call it for their own account; it requires the current password.
export const SELF_PASSWORD_VERB = "admin.self.password";

// Mirrors ext/admin minOperatorPasswordLen; the server enforces it.
export const MIN_OPERATOR_PASSWORD_LEN = 12;

export const auth = {
  async login(username: string, password: string): Promise<AuthSession> {
    return apiPost<AuthSession>("/admin/api/auth/login", { username, password });
  },

  async logout(): Promise<void> {
    try {
      await apiPost<{ ok: boolean }>("/admin/api/auth/logout");
    } catch (e) {
      if (e instanceof ApiError && e.kind === "rbac") return;
      throw e;
    }
  },

  // session() returns null when no valid session cookie is present, the
  // session itself when one exists. Used at app boot to decide login vs cluster.
  async session(): Promise<AuthSession | null> {
    try {
      return await apiGet<AuthSession>("/admin/api/auth/session");
    } catch (e) {
      if (e instanceof ApiError && e.kind === "rbac") return null;
      throw e;
    }
  },

  // changePassword changes the signed-in operator's own password, then signs
  // out and back in with the new one. A session keeps the restriction it was
  // opened with, so the fresh login is what lifts a must-change-password
  // session to a full one; it also proves the new password works.
  async changePassword(user: string, current: string, next: string): Promise<AuthSession> {
    await apiPost(`/admin/api/commands/${SELF_PASSWORD_VERB}`, { Current: current, New: next });
    await auth.logout();
    return auth.login(user, next);
  },
};
