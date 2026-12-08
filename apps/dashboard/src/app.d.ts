// See https://svelte.dev/docs/kit/types#app.d.ts
declare global {
  namespace App {}
  /** Short deterministic build hash of the dashboard bundle (defined by vite.config.ts). */
  const __DASHBOARD_BUILD__: string;
}
export {};
