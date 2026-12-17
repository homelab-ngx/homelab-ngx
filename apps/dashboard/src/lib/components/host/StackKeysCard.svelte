<script lang="ts">
  import { createQuery } from "@tanstack/svelte-query";
  import { describe } from "#lib/api/client.ts";
  import { fetchStackSSHKeys, keys } from "#lib/api/queries.ts";
  import Help from "#lib/components/Help.svelte";

  const sshKeys = createQuery(() => ({ queryKey: keys.sshKeys, queryFn: fetchStackSSHKeys }));
  let copied = $state("");

  async function copy(id: string, key: string) {
    try {
      if (navigator.clipboard) await navigator.clipboard.writeText(key);
      copied = id;
    } catch {
      copied = "";
    }
  }
</script>

<!-- Host SSH deploy key and per-stack keys used for private stack repositories. -->
<section id="stack-keys" class="scroll-mt-16 border-t border-line/60 pt-6" aria-labelledby="stack-keys-h">
  <h3 id="stack-keys-h" class="font-semibold">
    <Help label="Private Stack Repositories">
      This host fetches private stack repositories over SSH with its own read-only deploy key. Adding this key to a user or
      machine account covers every repository that account reaches, with that account's permissions.
    </Help>
  </h3>
  <p class="mt-1 text-xs text-muted">Add it to each repository as a deploy key, or to a user or machine account.</p>
  <p class="mt-1 text-xs text-muted">An account key grants read access to every repository that account reaches.</p>

  {#if sshKeys.error}
    <p role="alert" class="mt-3 rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(sshKeys.error)}</p>
  {:else if sshKeys.data}
    {@const data = sshKeys.data}
    <div class="mt-3">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <dl class="grid min-w-0 grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-1">
          <dt class="text-muted">Host Key Fingerprint</dt>
          <dd class="truncate" title={data.host.fingerprint}>{data.host.fingerprint}</dd>
        </dl>
        <button type="button" class="btn btn-sm" onclick={() => copy("host", data.host.public_key)}>
          {copied === "host" ? "Copied" : "Copy Key"}
        </button>
      </div>
      <pre class="mt-2 overflow-x-auto rounded-md bg-sunken p-3 text-xs">{data.host.public_key}</pre>
    </div>

    {#if data.stacks.length > 0}
      <div class="mt-4">
        <h4 class="label">Per-Stack Keys</h4>
        <div class="mt-2 overflow-x-auto rounded-lg border border-line bg-surface">
          <table class="w-full text-left">
            <thead>
              <tr class="border-b border-line bg-sunken">
                <th class="label px-3 py-2">Stack</th>
                <th class="label px-3 py-2 max-sm:hidden">Repository</th>
                <th class="label px-3 py-2 max-sm:hidden">Fingerprint</th>
                <th class="w-10 px-3 py-2"><span class="sr-only">Actions</span></th>
              </tr>
            </thead>
            <tbody class="divide-y divide-line">
              {#each data.stacks as k (k.stack ?? k.fingerprint)}
                <tr>
                  <td class="px-3 py-2 align-top">
                    {#if k.stack}
                      <a class="link font-medium" href="/stacks/{encodeURIComponent(k.stack)}">{k.stack}</a>
                    {:else}
                      <span class="text-muted">—</span>
                    {/if}
                    <dl class="mt-0.5 grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 text-xs sm:hidden">
                      {#if k.repo}<dt class="text-muted">Repository</dt><dd class="truncate" title={k.repo}>{k.repo}</dd>{/if}
                      <dt class="text-muted">Fingerprint</dt>
                      <dd class="truncate" title={k.fingerprint}>{k.fingerprint}</dd>
                    </dl>
                  </td>
                  <td class="max-w-56 truncate px-3 py-2 align-top max-sm:hidden" title={k.repo}>{k.repo ?? "—"}</td>
                  <td class="max-w-56 truncate px-3 py-2 align-top max-sm:hidden" title={k.fingerprint}>{k.fingerprint}</td>
                  <td class="px-3 py-2 text-right align-top">
                    <button type="button" class="btn btn-sm" onclick={() => copy(k.stack ?? k.fingerprint, k.public_key)}>
                      {copied === (k.stack ?? k.fingerprint) ? "Copied" : "Copy Key"}
                    </button>
                  </td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      </div>
    {/if}
  {:else}
    <p class="mt-3 text-muted">Loading…</p>
  {/if}
</section>
