import { redirect } from "@sveltejs/kit";

// Settings lives in the sidebar's Network and System groups; old links still point here.
export const load = () => redirect(308, "/settings/system");
