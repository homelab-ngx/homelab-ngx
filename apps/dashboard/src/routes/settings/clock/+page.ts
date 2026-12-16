import { redirect } from "@sveltejs/kit";

// Clock moved into General (/settings/system); old links and bookmarks still point here.
export const load = () => redirect(308, "/settings/system#clock");
