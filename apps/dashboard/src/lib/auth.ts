/** The daemon's bounds on a new password, in characters (it counts bytes; the floor holds for ASCII). */
export const MIN_PASSWORD = 10;
export const MAX_PASSWORD = 256;

/** Why a new password cannot be set yet: too short, too long, or the two entries differ. */
export type PasswordProblem = "short" | "long" | "differ";

/** Why a new password cannot be set yet, or undefined when it can. */
export function newPasswordProblem(password: string, again: string): PasswordProblem | undefined {
  if (password.length < MIN_PASSWORD) return "short";
  if (new TextEncoder().encode(password).length > MAX_PASSWORD) return "long";
  if (again !== password) return "differ";
  return undefined;
}
