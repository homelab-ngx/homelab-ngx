import { redirect } from "@sveltejs/kit";

// The page moved: channels are in Settings > General, the rest is in the header's tray.
// Stored notifications and bookmarks still point here.
export const load = ({ url }: { url: URL }) =>
  redirect(308, `/settings/system${url.search}${url.hash || "#notifications"}`);
