import { redirect } from "@sveltejs/kit";

// Console moved into General (/settings/system); old links and bookmarks still point here.
export const load = () => redirect(308, "/settings/system#console");
