import { redirect } from "@sveltejs/kit";

// Notifications moved into General; old links and bookmarks still point here.
export const load = ({ url }: { url: URL }) =>
  redirect(308, `/settings/system${url.search}${url.hash || "#notifications"}`);
