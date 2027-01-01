<script lang="ts">
  import { CircleArrowUp, ShieldAlert } from "@lucide/svelte";
  import type { Stack } from "#lib/api/client.ts";
  import { updateChipKind, type UpdateChipKind } from "#lib/stacks.ts";
  import Tooltip from "./Tooltip.svelte";

  interface Props {
    stack: Pick<Stack, "update_state" | "generation"> &
      Partial<Pick<Stack, "update_reasons" | "generations" | "approved" | "fetched" | "nixpkgs_rev">>;
    /** Icon-only badge with tooltip, for compact card footers. */
    compact?: boolean;
    /** Set true inside a card link so the tooltip adds no nested tab stop. */
    inLink?: boolean;
  }
  let { stack, compact = false, inLink = false }: Props = $props();

  const CHIP_WORD: Record<Exclude<UpdateChipKind, "needs_approval">, string> = {
    definition_app: "Definition and app",
    definition_packages: "Definition and packages",
    definition: "Definition update",
    app: "App update",
    dependencies: "Dependency update",
    packages: "Package update",
    owners: "Rebuild needed",
    ready: "Update ready",
  };

  /** App updates trump definition updates, which trump dependency/package updates. */
  const CHIP_TONE: Record<UpdateChipKind, string> = {
    needs_approval: "bg-warn-soft text-warn",
    app: "bg-accent-soft text-accent border border-accent/30",
    definition_app: "bg-accent-soft text-accent border border-accent/30",
    definition: "bg-sunken text-fg border border-line",
    definition_packages: "bg-sunken text-fg border border-line",
    owners: "bg-sunken text-fg border border-line",
    ready: "bg-sunken text-fg border border-line",
    dependencies: "bg-sunken text-muted",
    packages: "bg-sunken text-muted",
  };

  /** The icon carries the tone where a card draws the label in its text colour. */
  const ICON_TONE: Record<UpdateChipKind, string> = {
    needs_approval: "text-warn",
    app: "text-accent",
    definition_app: "text-accent",
    definition: "text-fg",
    definition_packages: "text-fg",
    owners: "text-fg",
    ready: "text-fg",
    dependencies: "text-muted",
    packages: "text-muted",
  };

  const kind = $derived(updateChipKind(stack));
  const label = $derived(
    !kind ? "" : kind === "needs_approval" ? "Awaiting approval" : CHIP_WORD[kind],
  );
</script>

<!-- What a stack has waiting, on its card and its page. -->
{#if kind && label}
  {@const tone = CHIP_TONE[kind]}
  {#if compact}
    <Tooltip {inLink}>
      <span class="inline-flex size-5 items-center justify-center rounded-full {tone}">
        {#if kind === "needs_approval"}
          <ShieldAlert class="size-3.5 {ICON_TONE[kind]}" aria-hidden="true" />
        {:else}
          <CircleArrowUp class="size-3.5 {ICON_TONE[kind]}" aria-hidden="true" />
        {/if}
        <span class="sr-only">{label}</span>
      </span>
      {#snippet content()}{label}{/snippet}
    </Tooltip>
  {:else}
    <span class="inline-flex items-center gap-1 rounded-full py-0.5 pr-2.5 pl-1.5 text-xs whitespace-nowrap {tone}">
      {#if kind === "needs_approval"}
        <ShieldAlert class="size-3.5 {ICON_TONE[kind]}" aria-hidden="true" />
      {:else}
        <CircleArrowUp class="size-3.5 {ICON_TONE[kind]}" aria-hidden="true" />
      {/if}
      {label}
    </span>
  {/if}
{/if}
