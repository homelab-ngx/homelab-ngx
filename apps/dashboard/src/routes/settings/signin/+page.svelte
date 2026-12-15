<script lang="ts">
  import { createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { markStale, poll, routesQuery } from "#lib/api/queries.ts";
  import Help from "#lib/components/Help.svelte";
  import HostSettingsPage from "#lib/components/host/HostSettingsPage.svelte";
  import SigninCard from "#lib/components/host/SigninCard.svelte";
  import { fetchSigninStatus, hostKeys, type HostSettings, type SigninStatus } from "#lib/host.ts";

  const client = useQueryClient();
  const routes = createQuery(() => routesQuery());
  const statusQuery = createQuery(() => ({
    queryKey: hostKeys.signinStatus,
    queryFn: fetchSigninStatus,
    refetchInterval: (q: { state: { data?: SigninStatus } }) =>
      q.state.data?.state === "starting" ? poll.live : poll.normal,
  }));

  let copiedUrl = $state("");

  async function copyUrl(url: string) {
    if (navigator.clipboard) {
      await navigator.clipboard.writeText(url);
      copiedUrl = url;
      setTimeout(() => {
        if (copiedUrl === url) copiedUrl = "";
      }, 2000);
    }
  }

  function handleSaved(baseSaved: (s: HostSettings) => void, next: HostSettings) {
    baseSaved(next);
    void markStale(client, "signin");
  }
</script>

<HostSettingsPage
  title="Sign-in"
  help="OIDC sign-in gate in front of host routes that require sign-in."
  section={(s) => s.signin}
>
  {#snippet card(p)}
    <SigninCard
      settings={p.settings}
      routes={routes.data ?? []}
      status={statusQuery.data}
      readOnly={p.readOnly}
      onSaved={(next) => handleSaved(p.onSaved, next)}
    />
  {/snippet}

  {#snippet below(p)}
    {@const urls = p.settings.signin.callback_urls ?? []}
    <section class="card">
      <h2 class="font-semibold">
        <Help label="Callback URLs">Register these redirect URLs in your OIDC provider client, one per domain with sign-in routes.</Help>
      </h2>
      {#if urls.length > 0}
        <ul class="mt-3 divide-y divide-line">
          {#each urls as u (u)}
            <li class="flex flex-wrap items-center justify-between gap-2 py-2 first:pt-0 last:pb-0">
              <span class="min-w-0 truncate" title={u}>{u}</span>
              <button type="button" class="btn btn-sm" onclick={() => void copyUrl(u)}>
                {copiedUrl === u ? "Copied" : "Copy"}
              </button>
            </li>
          {/each}
        </ul>
      {:else}
        <div class="mt-2 flex flex-wrap items-center justify-between gap-2 text-muted">
          <p>No routes require sign-in yet.</p>
          <a class="link" href="/routes">Go to Routes</a>
        </div>
      {/if}
    </section>

    {#if (statusQuery.data?.recent_errors?.length ?? 0) > 0}
      <section class="card mt-4">
        <h2 class="font-semibold">Recent Errors</h2>
        <pre class="mt-2 overflow-x-auto rounded-md bg-sunken p-3 font-mono text-xs text-bad">{statusQuery.data!.recent_errors.join("\n")}</pre>
      </section>
    {/if}
  {/snippet}
</HostSettingsPage>
