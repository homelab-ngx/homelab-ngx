<script lang="ts">
  import type { Snippet } from "svelte";
  import { page } from "$app/state";
  import { settingsSectionLabel } from "#lib/settings.ts";

  interface Props {
    /** The page's name, as in the sidebar. */
    title: string;
    /** Optional section context ("Network", "System", "Storage", "Backups"); inferred from the route by default. */
    section?: string;
    /** Optional link target for the section breadcrumb (e.g. "/storage" or "/backups"). */
    sectionHref?: string;
    /** Core host surface: renders the heading in core violet. */
    core?: boolean;
    /** Optional status pill shown beside the title. */
    status?: Snippet;
    /** Optional right-aligned state pill and page menu. */
    actions?: Snippet;
  }
  let { title, section, sectionHref, core = false, status, actions }: Props = $props();
  const context = $derived(section ?? settingsSectionLabel(page.url.pathname));
</script>

<!-- A Settings page's head: quiet section context and the heading. -->
<svelte:head><title>{title} · {context} · Homelab-ngx</title></svelte:head>

<p class="text-muted">
  {#if sectionHref}<a class="link" href={sectionHref}>{context}</a>{:else}{context}{/if} /
</p>
<div class="mt-1 flex flex-wrap items-start justify-between gap-x-3 gap-y-2">
  <div class="flex min-w-0 flex-1 flex-wrap items-center gap-3">
    <h1 class="text-2xl font-semibold tracking-tight md:text-3xl {core ? 'text-core' : ''}">{title}</h1>
    {@render status?.()}
  </div>
  {#if actions}<div class="flex flex-wrap items-center gap-2">{@render actions()}</div>{/if}
</div>
