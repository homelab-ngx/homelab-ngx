<script lang="ts">
  import { createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { api, call, describe, ProblemError, type Stack } from "#lib/api/client.ts";
  import { fetchChannels, keys, markStale } from "#lib/api/queries.ts";
  import Disclosure from "#lib/components/Disclosure.svelte";
  import Help from "#lib/components/Help.svelte";
  import { shortRev } from "#lib/format.ts";
  import { isNixpkgsCommit, nixpkgsLabel, pinnedNixpkgs, runningNixpkgs } from "#lib/stacks.ts";

  interface Props {
    stack: Stack;
  }
  let { stack }: Props = $props();

  const id = $props.id();
  const client = useQueryClient();
  const COMMIT = "commit";

  const channels = createQuery(() => ({ queryKey: keys.channels, queryFn: fetchChannels, staleTime: 3_600_000 }));
  const recommended = $derived(stack.approved?.manifest.nixpkgs ?? "");
  const running = $derived(runningNixpkgs(stack));
  /** The inputs of the running version that bring a nixpkgs of their own. */
  const pinned = $derived(stack.generations?.find((g) => g.id === stack.generation)?.own_nixpkgs ?? []);
  const choice = $derived(stack.nixpkgs ?? "");

  /** The picker's value: "" (the recommendation), a channel, or COMMIT; null until changed. */
  let picked = $state<string | null>(null);
  let commit = $state("");
  let pending = $state(false);
  let error = $state("");
  /** The choice the daemon called older than what runs, and the operator's consent to it. */
  let downgrade = $state<string | null>(null);
  let consent = $state(false);

  const current = $derived(isNixpkgsCommit(choice) ? COMMIT : choice);
  const selected = $derived(picked ?? current);
  const wanted = $derived(selected === COMMIT ? commit.trim() || (isNixpkgsCommit(choice) ? choice : "") : selected);
  const commitProblem = $derived(selected === COMMIT && commit.trim() !== "" && !isNixpkgsCommit(commit.trim()));
  const changed = $derived(wanted !== choice && !(selected === COMMIT && !isNixpkgsCommit(wanted)));
  const warned = $derived(downgrade !== null && downgrade === wanted);
  /** Channels to offer: the daemon's list, plus a chosen one it no longer lists. */
  const offered = $derived([...new Set([...(channels.data ?? []), ...(choice && !isNixpkgsCommit(choice) ? [choice] : [])])]);

  async function save(e: SubmitEvent) {
    e.preventDefault();
    if (!changed) return;
    pending = true;
    error = "";
    try {
      const body = warned && consent ? { nixpkgs: wanted, allow_downgrade: true } : { nixpkgs: wanted };
      const s = await call<Stack>(api.PATCH("/stacks/{name}", { params: { path: { name: stack.name } }, body }));
      client.setQueryData(keys.stack(stack.name), s);
      void markStale(client, "stacks");
      picked = null;
      commit = "";
      downgrade = null;
      consent = false;
    } catch (err) {
      if (err instanceof ProblemError && err.code === "nixpkgs_downgrade") {
        downgrade = wanted;
        consent = false;
      } else {
        error = describe(err);
      }
    } finally {
      pending = false;
    }
  }
</script>

<section aria-label="nixpkgs Version">
  <Disclosure label="nixpkgs Version" summary={isNixpkgsCommit(choice) ? shortRev(choice) : nixpkgsLabel(choice || recommended)} remember="stack-nixpkgs">
    {#snippet help()}
      The version of nixpkgs, the NixOS package collection, that this stack's packages come from. Unstable gets new versions first; a
      numbered release changes less and gets security fixes. When the version followed moves on, the stack shows an update. Going back to an older release can break a stack whose
      data a newer version already upgraded, such as a database.
    {/snippet}
  {#if !stack.approved}
    <p class="mt-2 text-muted">Approve the stack to choose a version.</p>
  {:else}
    <form class="grid gap-2" onsubmit={save}>
      <select class="input" aria-label="nixpkgs version" value={selected} onchange={(e) => (picked = e.currentTarget.value)}>
        <option value="">Stack default: {nixpkgsLabel(recommended)}</option>
        {#each offered as c (c)}
          <option value={c}>{nixpkgsLabel(c)}</option>
        {/each}
        <option value={COMMIT}>Other Commit</option>
      </select>
      {#if selected === COMMIT}
        <input
          class="input"
          aria-label="nixpkgs commit"
          aria-invalid={commitProblem}
          placeholder={isNixpkgsCommit(choice) ? choice : "nixpkgs commit, 40 characters"}
          autocomplete="off"
          spellcheck="false"
          bind:value={commit}
        />
        {#if commitProblem}<p class="text-xs text-warn">A commit is the full 40-character hash.</p>{/if}
      {/if}
      {#if warned}
        <div role="alert" class="rounded-md border border-warn/40 bg-warn-soft p-3">
          <p class="font-medium text-warn">Older than the version running now.</p>
          <p class="mt-1">Data a newer version upgraded, such as a database, may not be readable. Back up first.</p>
          <label class="mt-2 flex items-start gap-2">
            <input type="checkbox" class="mt-0.5 accent-accent" bind:checked={consent} />
            <span>Go back anyway</span>
          </label>
        </div>
      {/if}
      {#if error}<p role="alert" class="text-xs text-bad">{error}</p>{/if}
      <div class="flex flex-wrap items-center gap-3">
        <button type="submit" class="btn btn-primary" disabled={pending || !changed || (warned && !consent)}>{pending ? "Applying…" : "Apply"}</button>
        <p class="text-xs text-muted">The change applies at the next update.</p>
      </div>
    </form>
    <dl class="mt-3 grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-1">
      <dt class="text-muted">Now</dt>
      <dd>{running ? shortRev(running) : "not built"}</dd>
      {#if stack.nixpkgs_rev && stack.nixpkgs_rev !== running}
        <dt class="text-muted">After Update</dt>
        <dd>{shortRev(stack.nixpkgs_rev)}</dd>
      {/if}
    </dl>
    {#if pinned.length > 0}
      <div class="mt-3">
        <p class="label">
          <Help label="Pinned in Stack Definition">
            These parts of the stack come from a flake that brings its own nixpkgs, so the version chosen above does not change them. The
            stack's repo decides this.
          </Help>
        </p>
        <table class="mt-1 w-full border-collapse text-left tabular-nums">
          <thead>
            <tr class="border-b border-line">
              <th scope="col" class="label py-1.5 pr-3">Input</th>
              <th scope="col" class="label py-1.5 pr-3">nixpkgs</th>
              <th scope="col" class="label py-1.5">Commit</th>
            </tr>
          </thead>
          <tbody>
            {#each pinned as p (p.input)}
              <tr class="border-b border-line last:border-0">
                <td class="py-1.5 pr-3 break-words">{p.input}</td>
                <td class="py-1.5 pr-3 {pinnedNixpkgs(p) ? '' : 'text-muted'}">{pinnedNixpkgs(p) || "–"}</td>
                <td class="py-1.5 {p.rev ? '' : 'text-muted'}">{p.rev ? shortRev(p.rev) : "–"}</td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    {/if}
  {/if}
  </Disclosure>
</section>
