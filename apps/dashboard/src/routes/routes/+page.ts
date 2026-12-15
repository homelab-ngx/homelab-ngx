import { redirect } from "@sveltejs/kit";

export const load = ({ url }: { url: URL }) => redirect(308, `/settings/proxy-rules${url.search}`);
