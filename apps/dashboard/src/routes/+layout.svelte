<script lang="ts">
  import "../app.css";
  import { QueryClient, QueryClientProvider } from "@tanstack/svelte-query";
  import { Tooltip } from "bits-ui";
  import type { Snippet } from "svelte";
  import { page } from "$app/state";
  import { NAV, SETTINGS, current, wide } from "#lib/nav.ts";
  import Shell from "#lib/components/Shell.svelte";
  import Installer from "#lib/components/installer/Installer.svelte";
  import SignIn from "#lib/components/SignIn.svelte";
  import { api, call, DEMO, type Schema } from "#lib/api/client.ts";
  import { watchEnds } from "#lib/api/sync.ts";
  import { session } from "#lib/auth.svelte.ts";

  let { children }: { children: Snippet } = $props();

  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: 5_000, retry: 1, refetchIntervalInBackground: false } },
  });

  // When an operation ends, what it changed is read again at once, on
  // whichever page is open.
  $effect(() => watchEnds(client));

  // One password unlocks the dashboard; until it is given, the sign-in
  // screen is all the page shows.
  $effect(() => {
    void session.check();
  });

  // The installer stick's daemon serves only the installer: the page is
  // all it shows. Any other host answers that the installer is not active.
  let installer = $state<Schema<"InstallerState"> | null>(null);
  let ready = $state(false);
  $effect(() => {
    call(api.GET("/installer"))
      .then((s) => (installer = s.active ? s : null))
      .catch(() => (installer = null))
      .finally(() => (ready = true));
  });

  $effect(() => {
    // Makes the dashboard installable; the worker passes every request through.
    if ("serviceWorker" in navigator) {
      navigator.serviceWorker.register("/sw.js").catch((e: unknown) => console.warn("service worker registration failed", e));
    }
  });
</script>

<QueryClientProvider {client}>
  <Tooltip.Provider delayDuration={250}>
    {#if session.gate === "setup" || session.gate === "login"}
    <SignIn setup={session.gate === "setup"} />
  {:else if session.gate === "checking"}
    <!-- Not known yet. -->
  {:else if installer}
    <Installer initial={installer} />
  {:else if ready && page.url.pathname === "/power"}
    <!-- The power page stands alone: while the host is away no other page works. -->
    <div class="flex min-h-dvh flex-col">
      {#if DEMO}
        <p class="bg-accent-soft px-4 py-1 text-center text-xs text-accent">This is a demo with sample data. Reloading the page resets it.</p>
      {/if}
      <main class="mx-auto w-full max-w-lg flex-1 px-4 pt-12 pb-10 sm:pt-[12vh]">
        {@render children()}
      </main>
    </div>
  {:else if ready && page.url.pathname.startsWith("/shell/")}
    <!-- A stack shell's window holds the terminal and nothing else. -->
    <div class="h-dvh bg-sunken">{@render children()}</div>
  {:else if ready}
    <Shell active={current(page.url.pathname)} nav={NAV} settings={SETTINGS} wide={wide(page.url.pathname)}>
      {@render children()}
    </Shell>
  {/if}
  </Tooltip.Provider>
</QueryClientProvider>
