/**
 * Stack variables: the values the operator fills in on the host. A manifest
 * declares paths (host directories bound into the stack), addresses (network
 * addresses the stack may reach or be reached from), settings (plain env
 * values) and secrets; the operator may add plain or secret ones too.
 */
import { ProblemError, type Schema, type Stack } from "./api/client";

export type StackVariable = Schema<"StackVariable">;
export type VariableKind = StackVariable["kind"];

/** The daemon's rule for a variable name. */
export const NAME_RE = /^[A-Z][A-Z0-9_]{0,63}$/;

/** Why a name is refused, or "" when it is a valid one. */
export function nameProblem(name: string): string {
  if (!name) return "";
  if (NAME_RE.test(name)) return "";
  if (name.length > 64) return "At most 64 characters.";
  if (!/^[A-Z]/.test(name)) return "Start with a capital letter.";
  return "Use only A-Z, 0-9 and _.";
}

/** A random key: 32 bytes as hex, which every reader takes as is (env-safe). */
export function generateKey(bytes = 32): string {
  const b = crypto.getRandomValues(new Uint8Array(bytes));
  return Array.from(b, (x) => x.toString(16).padStart(2, "0")).join("");
}

/** Required variables with no value, stored or a default: what an install or update waits for. Declined path grants need no value. */
export function missingVariables(s: Stack, declined?: Iterable<string>): string[] {
  const skip = new Set(declined ?? s.declined_grants ?? []);
  return s.variables
    .filter((v) => v.required && v.source === "unset" && !(v.kind === "path" && skip.has(`storage:${v.name}`)))
    .map((v) => v.name);
}

export interface VariableGroups {
  path: StackVariable[];
  address: StackVariable[];
  env: StackVariable[];
  secret: StackVariable[];
  own: StackVariable[];
}

/** Declared variables by kind (in the daemon's manifest order), then the operator's own. */
export function groupVariables(vars: StackVariable[]): VariableGroups {
  const g: VariableGroups = { path: [], address: [], env: [], secret: [], own: [] };
  for (const v of vars) (v.declared ? g[v.kind] : g.own).push(v);
  return g;
}

/** A declared variable is unfilled and the stack cannot be installed or updated without it. */
export const needsValue = (v: StackVariable) => v.required && v.source === "unset";

/** The manifest itself binds the path read-only, so it cannot be made writable here. */
export const declaredReadOnly = (v: StackVariable) => !!v.read_only && !v.read_only_by_operator;

const kindWords: Record<VariableKind, string> = { env: "a setting", secret: "a secret", path: "a path", address: "an address" };

/** A refused save in words, for the row it belongs to. */
export function variableError(e: unknown, v: Pick<StackVariable, "name" | "kind" | "single">): string {
  if (!(e instanceof ProblemError)) return e instanceof Error ? e.message : String(e);
  // The daemon prefixes "NAME: "; the row already names it.
  const why = e.detail.startsWith(`${v.name}: `) ? e.detail.slice(v.name.length + 2) : e.detail;
  switch (e.code) {
    case "invalid_path":
      return `${why}. Create the folder here, or name one that exists.`;
    case "invalid_address":
      return v.single ? `${why}.` : `${why}. Use IPv4 addresses or ranges, separated by commas.`;
    case "kind_mismatch":
      return `Declared as ${kindWords[v.kind]}; it cannot be made secret.`;
    case "secret_stays_secret":
      return "A secret stays a secret. Enter a new value instead.";
    case "variables_unreadable":
      return "Variables are sealed to another host's key. Unlock them first.";
    default:
      return e.detail || e.message;
  }
}

/** The words an address variable may hold for the host's networks, in the order the row shows them. */
export const ADDRESS_WORDS = [
  { word: "lan", label: "LAN" },
  { word: "vpn", label: "VPN" },
  { word: "tailnet", label: "Tailnet" },
] as const;
export type AddressWord = (typeof ADDRESS_WORDS)[number]["word"];
const isWord = (s: string): s is AddressWord => ADDRESS_WORDS.some((w) => w.word === s);

/** An address value split into its words and the other addresses, as typed. */
export function addressParts(value: string): { words: AddressWord[]; other: string } {
  const entries = value.split(/[\s,]+/).filter(Boolean);
  return { words: entries.filter(isWord), other: entries.filter((e) => !isWord(e)).join(", ") };
}

/** The address value of ticked words and other addresses: the words first, then the rest. */
export function addressValue(words: readonly AddressWord[], other: string): string {
  const ticked = ADDRESS_WORDS.map((w) => w.word).filter((w) => words.includes(w));
  return [...ticked, ...other.split(/[\s,]+/).filter(Boolean)].join(",");
}

/**
 * What the stack gets for an address value on this host: each ticked
 * network's CIDRs, then the custom addresses; and the ticked networks that
 * are off on this host, which add nothing.
 */
export function addressPreview(value: string, networks: Schema<"StackAddressNetworks">): { addresses: string[]; off: AddressWord[] } {
  const { words, other } = addressParts(value);
  const nets: Record<AddressWord, string[]> = { lan: networks.lan ?? [], vpn: networks.vpn ?? [], tailnet: networks.tailnet ?? [] };
  const ticked = ADDRESS_WORDS.map((w) => w.word).filter((w) => words.includes(w));
  return {
    addresses: [...ticked.flatMap((w) => nets[w]), ...other.split(/[\s,]+/).filter(Boolean)],
    off: ticked.filter((w) => nets[w].length === 0),
  };
}
