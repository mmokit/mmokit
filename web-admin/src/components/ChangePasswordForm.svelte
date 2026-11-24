<script lang="ts">
  // Self-service password change for the signed-in operator, shared by the
  // forced first-run screen and Settings. The server enforces every rule
  // checked here; the client checks only spare a round trip.
  import { auth, MIN_OPERATOR_PASSWORD_LEN } from "$lib/auth";
  import { ApiError } from "$lib/api";
  import { Loader2 } from "$lib/icons";
  import type { AuthSession } from "$lib/types";

  type Props = {
    user: string;
    onChanged: (s: AuthSession) => void;
    submitLabel?: string;
  };
  let { user, onChanged, submitLabel = "change password" }: Props = $props();

  let current = $state("");
  let next = $state("");
  let confirm = $state("");
  let submitting = $state(false);
  let error = $state("");

  function validate(): string {
    if (next.length < MIN_OPERATOR_PASSWORD_LEN) {
      return `New password must be at least ${MIN_OPERATOR_PASSWORD_LEN} characters.`;
    }
    if (next === current) return "New password must differ from the current one.";
    if (next !== confirm) return "New password and confirmation differ.";
    return "";
  }

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    if (submitting) return;
    error = validate();
    if (error) return;
    submitting = true;
    try {
      const s = await auth.changePassword(user, current, next);
      current = next = confirm = "";
      onChanged(s);
    } catch (err) {
      error =
        err instanceof ApiError && err.kind === "network"
          ? "Could not reach the server."
          : (err as Error).message;
    } finally {
      submitting = false;
    }
  }
</script>

<form class="space-y-3" onsubmit={submit}>
  <!-- Lets password managers associate the new password with this account. -->
  <input type="text" autocomplete="username" value={user} hidden readonly />

  <label class="block font-mono text-[9.5px] text-[var(--text-muted)] uppercase tracking-[0.14em]" for="cp-current">
    current password
  </label>
  <input
    id="cp-current"
    type="password"
    autocomplete="current-password"
    class="field w-full"
    bind:value={current}
    required
  />

  <label class="block font-mono text-[9.5px] text-[var(--text-muted)] uppercase tracking-[0.14em]" for="cp-new">
    new password · at least {MIN_OPERATOR_PASSWORD_LEN} characters
  </label>
  <input
    id="cp-new"
    type="password"
    autocomplete="new-password"
    minlength={MIN_OPERATOR_PASSWORD_LEN}
    class="field w-full"
    bind:value={next}
    required
  />

  <label class="block font-mono text-[9.5px] text-[var(--text-muted)] uppercase tracking-[0.14em]" for="cp-confirm">
    confirm new password
  </label>
  <input
    id="cp-confirm"
    type="password"
    autocomplete="new-password"
    class="field w-full"
    bind:value={confirm}
    required
  />

  {#if error}
    <div class="font-mono text-[10.5px] text-ember-300 px-2 py-1 bg-ember-400/[0.06] border border-ember-400/30 rounded tracking-tight">
      ✕ {error}
    </div>
  {/if}

  <button
    type="submit"
    class="btn-phosphor w-full flex items-center justify-center gap-2"
    disabled={submitting}
  >
    {#if submitting}<Loader2 class="w-3.5 h-3.5 animate-spin" />{/if}
    {submitLabel}
  </button>
</form>
