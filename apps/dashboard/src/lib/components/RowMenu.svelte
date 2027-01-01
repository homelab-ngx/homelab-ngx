<script lang="ts" module>
  export interface MenuItem {
    label: string;
    onSelect: () => void;
    /** Destructive: set apart at the end, in the fault colour. */
    danger?: boolean;
    disabled?: boolean;
    /** Why a disabled item cannot be chosen, or what an enabled one does. */
    title?: string;
    /** When defined, rendered as a checkbox toggle item with a switch on the right. */
    checked?: boolean;
    /** Draw a separator line above this item. */
    separatorBefore?: boolean;
  }
</script>

<script lang="ts">
  import { Ellipsis, EllipsisVertical } from "@lucide/svelte";
  import { DropdownMenu } from "bits-ui";

  interface Props {
    /** What the row is, for the button's spoken name. */
    name: string;
    items: MenuItem[];
    /** Dots on end: a page's or a card's menu rather than a row's. */
    vertical?: boolean;
    /** No box at rest: for a list where every row has a menu. */
    quiet?: boolean;
  }
  let { name, items, vertical = false, quiet = false }: Props = $props();

  const plain = $derived(items.filter((i) => !i.danger));
  const danger = $derived(items.filter((i) => i.danger));
</script>

<!-- A row's rarer actions: the row keeps at most one
     button, the rest live here, the destructive ones last. -->
{#if items.length}
  <DropdownMenu.Root>
    <DropdownMenu.Trigger
      class="{vertical ? 'btn h-9 w-9 justify-center px-0' : 'btn btn-sm px-1.5'} {quiet
        ? 'border-transparent bg-transparent text-muted hover:border-line hover:text-fg data-[state=open]:border-line data-[state=open]:text-fg'
        : ''}"
      aria-label="More actions for {name}"
    >
      {#if vertical}<EllipsisVertical class="size-4" aria-hidden="true" />{:else}<Ellipsis class="size-4" aria-hidden="true" />{/if}
    </DropdownMenu.Trigger>
    <DropdownMenu.Portal>
      <DropdownMenu.Content align="end" sideOffset={6} class="z-50 min-w-44 rounded-md border border-line bg-surface p-1 shadow-lg">
        {#each plain as item, idx (item.label)}
          {#if item.separatorBefore && idx > 0}
            <DropdownMenu.Separator class="my-1 border-t border-line" />
          {/if}
          {#if item.checked !== undefined}
            <DropdownMenu.CheckboxItem
              checked={item.checked}
              disabled={item.disabled}
              title={item.title}
              onCheckedChange={() => item.onSelect()}
              class="flex cursor-default items-center justify-between gap-4 rounded px-2.5 py-1.5 outline-none data-disabled:opacity-50 data-highlighted:bg-sunken"
            >
              <span>{item.label}</span>
              <span
                aria-hidden="true"
                class="relative inline-flex h-4 w-7 shrink-0 items-center rounded-full transition-colors {item.checked ? 'bg-accent' : 'bg-line'}"
              >
                <span
                  class="inline-block size-3 rounded-full bg-surface transition-transform {item.checked ? 'translate-x-3.5' : 'translate-x-0.5'}"
                ></span>
              </span>
            </DropdownMenu.CheckboxItem>
          {:else}
            <DropdownMenu.Item
              disabled={item.disabled}
              title={item.title}
              onSelect={item.onSelect}
              class="cursor-default rounded px-2.5 py-1.5 outline-none data-disabled:opacity-50 data-highlighted:bg-sunken"
            >
              {item.label}
            </DropdownMenu.Item>
          {/if}
        {/each}
        {#if plain.length && danger.length}<DropdownMenu.Separator class="my-1 border-t border-line" />{/if}
        {#each danger as item (item.label)}
          <DropdownMenu.Item
            disabled={item.disabled}
            title={item.title}
            onSelect={item.onSelect}
            class="cursor-default rounded px-2.5 py-1.5 text-bad outline-none data-disabled:opacity-50 data-highlighted:bg-bad-soft"
          >
            {item.label}
          </DropdownMenu.Item>
        {/each}
      </DropdownMenu.Content>
    </DropdownMenu.Portal>
  </DropdownMenu.Root>
{/if}
