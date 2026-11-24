<script lang="ts">
  // Shown instead of the dashboard while the session is restricted to a
  // password change (AuthSession.mustChangePassword): the first sign-in with
  // the one-time credential the server printed or wrote on first run.
  import { auth } from "$lib/auth";
  import type { AuthSession } from "$lib/types";
  import ChangePasswordForm from "../components/ChangePasswordForm.svelte";

  type Props = {
    user: string;
    onChanged: (s: AuthSession) => void;
    onSignedOut: () => void;
  };
  let { user, onChanged, onSignedOut }: Props = $props();

  async function signOut() {
    try {
      await auth.logout();
    } finally {
      onSignedOut();
    }
  }
</script>

<main class="h-full relative flex items-center justify-center overflow-hidden">
  <div class="w-[360px] relative z-10 page-in">
    <div class="surface p-6 backdrop-blur-sm" style="background: linear-gradient(180deg, rgba(15, 20, 34, 0.7) 0%, rgba(10, 13, 22, 0.85) 100%);">
      <div class="eyebrow mb-1">auth · {user}</div>
      <h1 class="font-mono text-[15px] text-[var(--text-bright)] font-semibold mb-2 tracking-tight">
        set a new password
      </h1>
      <p class="font-mono text-[10.5px] text-[var(--text-muted)] mb-5 leading-relaxed">
        You signed in with a one-time password. Choose your own before the
        dashboard opens; the one-time password stops working.
      </p>

      <ChangePasswordForm {user} {onChanged} submitLabel="set password and continue" />

      <button
        type="button"
        class="mt-3 w-full font-mono text-[10.5px] text-[var(--text-dim)] hover:text-[var(--text-muted)]"
        onclick={signOut}
      >
        sign out
      </button>
    </div>
  </div>
</main>
