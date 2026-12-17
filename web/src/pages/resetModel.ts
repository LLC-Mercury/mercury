// The logic of the password reset pages, apart from React so it can be tested.

/** The server's rule (the same as at registration): at least this many characters. */
export const MIN_PASSWORD = 8;
/** The server refuses longer than this many bytes. */
export const MAX_PASSWORD_BYTES = 1024;

export type PasswordProblem = "too_short" | "too_long" | "mismatch";

/** What is wrong with the new password and its repetition, or null. Counts characters as the server does. */
export function passwordProblem(password: string, repeat: string): PasswordProblem | null {
  if ([...password].length < MIN_PASSWORD) return "too_short";
  if (new TextEncoder().encode(password).length > MAX_PASSWORD_BYTES) return "too_long";
  if (password !== repeat) return "mismatch";
  return null;
}

const KEY = "mercury:reset-token";

/**
 * The token of a reset link: the address' ?token=, else the one kept for a
 * reload (the address is cleaned of it, so it does not stay in history).
 * Only a plausible token counts: letters, digits, "-" and "_".
 */
export function resetToken(search: string, kept: string | null): string | null {
  const fromUrl = new URLSearchParams(search).get("token");
  const tok = fromUrl ?? kept;
  return tok && /^[A-Za-z0-9_-]{16,200}$/.test(tok) ? tok : null;
}

export function keepResetToken(token: string | null) {
  try {
    if (token) sessionStorage.setItem(KEY, token);
    else sessionStorage.removeItem(KEY);
  } catch {
    /* storage may be off: a reload then asks for a new link */
  }
}

export function keptResetToken(): string | null {
  try {
    return sessionStorage.getItem(KEY);
  } catch {
    return null;
  }
}

export type ResetPage = "forgot" | "reset";

/** Which of the two pages an address is, or null. */
export function resetPageOf(pathname: string): ResetPage | null {
  const p = pathname.length > 1 ? pathname.replace(/\/+$/, "") : pathname;
  return p === "/forgot" ? "forgot" : p === "/reset" ? "reset" : null;
}

export type ResetFailure = "dead" | "limited" | "weak" | "disabled" | "other";

/** How a failed reset call is told to the person. */
export function resetFailure(code: string | undefined): ResetFailure {
  switch (code) {
    case "reset_invalid":
      return "dead";
    case "rate_limited":
      return "limited";
    case "validation":
      return "weak";
    case "account_disabled":
      return "disabled";
    default:
      return "other";
  }
}
