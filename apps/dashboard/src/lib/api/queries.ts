/**
 * Fetchers shared by the pages. The keys, how often an answer is read again
 * and what a change makes stale are in sync.ts, and passed on from here.
 */
import {
  api,
  call,
  type AssistantLimits,
  type AssistantSettings,
  type Draft,
  type DraftSummary,
  type Marketplace,
  type MarketplaceSearchApp,
  type Schema,
  type StackSSHKeys,
  type StackUpdate,
} from "./client";

export const fetchUpdates = (stack = "", limit = 50) =>
  call<StackUpdate[]>(api.GET("/stack-updates", { params: { query: { stack: stack || undefined, limit } } }));
export const fetchChannels = () => call<{ channels: string[] }>(api.GET("/stacks-nixpkgs")).then((r) => r.channels);
export const fetchNixStore = () => call<Schema<"NixStore">>(api.GET("/stacks-store"));
export const fetchAssistant = () => call<AssistantSettings>(api.GET("/settings/assistant"));
export const fetchAssistantLimits = () => call<AssistantLimits>(api.GET("/settings/assistant/limits"));
export const fetchDrafts = () => call<DraftSummary[]>(api.GET("/drafts"));
export const fetchDraft = (name: string) => call<Draft>(api.GET("/drafts/{name}", { params: { path: { name } } }));
export const fetchMarketplaces = () => call<Marketplace[]>(api.GET("/marketplaces"));
export const searchMarketplaces = (q = "") =>
  call<MarketplaceSearchApp[]>(api.GET("/marketplaces-search", { params: { query: { q: q || undefined } } }));
export const fetchStackFiles = (name: string) => call<Schema<"StackFiles">>(api.GET("/stacks/{name}/files", { params: { path: { name } } }));
export const fetchUpdate = (id: number) =>
  call<StackUpdate>(api.GET("/stack-updates/{id}", { params: { path: { id } } }));
export const fetchStacksLock = () => call<Schema<"StackLock">>(api.GET("/stacks-lock"));
export const fetchStackSSHKeys = () => call<StackSSHKeys>(api.GET("/stacks-ssh-keys"));

export { busy, markStale, fetchRoutes, fetchServices, fetchStack, fetchStacks, keys, poll, pollWhile, reread, routesQuery, servicesQuery, stackQuery, stacksQuery, type Change } from "./sync";
