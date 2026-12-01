import { redirect } from "@sveltejs/kit";

// Configuration was renamed to Settings; old links and bookmarks still point here.
export const load = ({ params }: { params: { name: string } }) =>
  redirect(308, `/stacks/${encodeURIComponent(params.name)}/settings`);
