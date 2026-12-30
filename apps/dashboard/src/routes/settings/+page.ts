import { redirect } from "@sveltejs/kit";

// Settings lives in the sidebar's Settings group; old links still point here.
export const load = ({ url }: { url: URL }) => redirect(308, `/settings/system${url.search}${url.hash}`);
