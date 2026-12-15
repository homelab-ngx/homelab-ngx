<script lang="ts">
  import { QueryClientProvider, type QueryClient } from "@tanstack/svelte-query";
  import type { Schema } from "#lib/api/client.ts";
  import type { ReleaseNote } from "./changelog.ts";
  import type { CoreDeploy, ImageStatus } from "./core.ts";
  import ImageCard from "./ImageCard.svelte";

  interface Props {
    client: QueryClient;
    image: ImageStatus;
    releases?: readonly ReleaseNote[];
    deploy?: CoreDeploy;
    queuedUpdate?: Schema<"Job">;
    busy?: boolean;
    onStarted?: (d: CoreDeploy) => void;
    onChecked?: (st: ImageStatus) => void;
    onReboot?: () => void;
  }
  let {
    client,
    image,
    releases = [],
    deploy,
    queuedUpdate,
    busy = false,
    onStarted,
    onChecked,
    onReboot = () => {},
  }: Props = $props();
</script>

<QueryClientProvider {client}>
  <ImageCard {image} {releases} {deploy} {queuedUpdate} {busy} {onReboot} {onStarted} {onChecked} />
</QueryClientProvider>
