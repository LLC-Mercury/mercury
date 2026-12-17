// What the console tells after an invitation is created or sent again.

/** The parts of the server's answer this logic needs. */
export type InviteAnswer = { emailed: boolean; email_error?: string };

export type InviteOutcome =
  /** The email went out. */
  | { kind: "sent" }
  /** No email: the inviter passes the link on by hand. why says whether that is the server's setup or a failure. */
  | { kind: "link"; why: "no_mail" | "limited" | "failed"; code?: string };

export function inviteOutcome(res: InviteAnswer): InviteOutcome {
  if (res.emailed) return { kind: "sent" };
  if (!res.email_error) return { kind: "link", why: "no_mail" };
  if (res.email_error === "rate_limited") return { kind: "link", why: "limited", code: res.email_error };
  return { kind: "link", why: "failed", code: res.email_error };
}

/** A short reason for a failed send, for the sentence that follows "could not send". */
export type MailFailure = "refused" | "unreachable" | "login" | "other";

export function mailFailure(code: string | undefined): MailFailure {
  switch (code) {
    case "email_rejected":
    case "invalid":
      return "refused";
    case "email_unreachable":
      return "unreachable";
    case "email_auth":
      return "login";
    default:
      return "other";
  }
}

/** Whether a pending invite can be sent again from here: the server has email and the person may manage invites. */
export function canResend(serverEmail: boolean | undefined, canManage: boolean): boolean {
  return serverEmail === true && canManage;
}
