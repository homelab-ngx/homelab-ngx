import { redirect } from "@sveltejs/kit";

// History moved into the Versions dialog on Overview; old links and bookmarks still point here.
export const load = ({ params }: { params: { name: string } }) =>
  redirect(308, `/stacks/${encodeURIComponent(params.name)}?versions=1`);
