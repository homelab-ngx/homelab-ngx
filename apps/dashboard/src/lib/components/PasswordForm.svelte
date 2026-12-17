<script lang="ts">
  import { api, call, describe } from "#lib/api/client.ts";
  import { MAX_PASSWORD, MIN_PASSWORD, newPasswordProblem, type PasswordProblem } from "#lib/auth.ts";
  import Modal from "./Modal.svelte";

  interface Props {
    open: boolean;
    onOpenChange: (open: boolean) => void;
    onSaved?: () => void;
  }
  let { open, onOpenChange, onSaved }: Props = $props();

  const id = $props.id();
  let current = $state("");
  let password = $state("");
  let again = $state("");
  let error = $state("");
  let done = $state(false);
  let pending = $state(false);

  const PROBLEM: Record<PasswordProblem, string> = {
    short: `The password needs at least ${MIN_PASSWORD} characters.`,
    long: `The password may have at most ${MAX_PASSWORD} characters.`,
    differ: "The two passwords differ.",
  };
  const problem = $derived.by(() => {
    if (!current) return "Enter the current password.";
    const p = newPasswordProblem(password, again);
    return p ? PROBLEM[p] : "";
  });

  function reset() {
    current = "";
    password = "";
    again = "";
    error = "";
    done = false;
  }

  function handleOpenChange(next: boolean) {
    if (pending) return;
    if (!next) reset();
    onOpenChange(next);
  }

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    if (problem) return;
    pending = true;
    error = "";
    done = false;
    try {
      await call(api.PUT("/auth/password", { body: { current_password: current, password } }));
      current = password = again = "";
      error = "";
      if (onSaved) {
        onSaved();
        onOpenChange(false);
      } else {
        done = true;
      }
    } catch (err) {
      error = describe(err);
    } finally {
      pending = false;
    }
  }
</script>

<Modal
  {open}
  onOpenChange={handleOpenChange}
  locked={pending}
  title="Change Password"
  description="Changing the password signs out every other browser."
>
  <form id="{id}-form" class="grid gap-3" onsubmit={submit}>
    <input type="text" name="username" autocomplete="username" value="homelab" hidden readonly />
    <div class="grid gap-1">
      <label for="{id}-current" class="text-muted">Current Password</label>
      <input
        id="{id}-current"
        type="password"
        class="input"
        autocomplete="current-password"
        bind:value={current}
        oninput={() => (done = false)}
      />
    </div>
    <div class="grid gap-1">
      <label for="{id}-new" class="text-muted">New Password</label>
      <input
        id="{id}-new"
        type="password"
        class="input"
        autocomplete="new-password"
        bind:value={password}
        oninput={() => (done = false)}
      />
    </div>
    <div class="grid gap-1">
      <label for="{id}-again" class="text-muted">Confirm New Password</label>
      <input
        id="{id}-again"
        type="password"
        class="input"
        autocomplete="new-password"
        bind:value={again}
        oninput={() => (done = false)}
      />
    </div>
    {#if error}<p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>{/if}
    {#if done}<p role="status" class="rounded-md bg-ok-soft px-3 py-2 text-ok">Password changed.</p>{/if}
  </form>
  {#snippet notice()}
    {#if problem && !done}<p class="text-right text-xs text-muted">{problem}</p>{/if}
  {/snippet}
  {#snippet actions()}
    <button type="submit" form="{id}-form" class="btn btn-primary" disabled={pending || !!problem} title={problem || undefined}>
      {pending ? "Changing…" : "Change Password"}
    </button>
  {/snippet}
</Modal>
