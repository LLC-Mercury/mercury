import { AnimatePresence, m } from "motion/react";
import { useEffect, useState, type FormEvent } from "react";
import { api, ApiError, type Account, type CustomRole, type Invite, type InviteResult, type Member, type Orbit, type Role, type ScopedArea } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { cachedMeta, loadMeta } from "../signin";
import { Roles } from "./Roles";
import { useAccountText } from "./accountStrings";
import { canResend, inviteOutcome, mailFailure } from "./inviteModel";
import { useInviteText } from "./inviteStrings";
import { useRolesText } from "./rolesStrings";

const rank: Record<Role, number> = { viewer: 1, editor: 2, admin: 3, owner: 4 };
const assignable: Role[] = ["admin", "editor", "viewer"];

/** Roles the current member may hand out: strictly below their own, admins and owners only. */
function grantable(my: Role): Role[] {
  if (rank[my] < rank.admin) return [];
  return assignable.filter((r) => rank[r] < rank[my]);
}

export function Members(props: {
  orbit: Orbit;
  account: Account;
  members: Member[];
  invites: Invite[];
  /** Assistants, flows and libraries, for the "only these" lists of a role. */
  items: Record<ScopedArea, { id: string; name: string }[]>;
  /** The member may manage custom roles (an admin or owner with edit access to members). */
  canEditRoles: boolean;
  onChanged: () => void;
  onLeft: () => void;
}) {
  const { orbit, account, members, invites, items, canEditRoles, onChanged, onLeft } = props;
  const { t, lang } = useI18n();
  const rt = useRolesText();
  const at = useAccountText();
  const [transferTo, setTransferTo] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [custom, setCustom] = useState<CustomRole[]>([]);
  const it = useInviteText();
  const [serverMail, setServerMail] = useState<boolean | undefined>(() => cachedMeta()?.email);
  useEffect(() => {
    loadMeta().then((m) => setServerMail(m?.email));
  }, []);
  const [resending, setResending] = useState<string | null>(null);
  const [resent, setResent] = useState<{ email: string; res: InviteResult } | null>(null);
  const my = orbit.role;
  const roles = grantable(my);
  const loadCustom = () => {
    if (!canEditRoles) return setCustom([]);
    api
      .roles(orbit.id)
      .then(setCustom)
      .catch(() => setCustom([]));
  };
  // The member list is reloaded after any role change, here or in another console.
  // eslint-disable-next-line react-hooks/exhaustive-deps
  useEffect(loadCustom, [members, canEditRoles, orbit.id]);
  const assignable = custom.filter((r) => rank[r.base_role] < rank[my]);
  const dateFmt = new Intl.DateTimeFormat(lang, { day: "numeric", month: "long" });

  const run = async (fn: () => Promise<unknown>) => {
    setError(null);
    try {
      await fn();
      onChanged();
    } catch (e) {
      setError(errorText(t, e));
    }
  };

  return (
    <>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      <ul className="members">
        <AnimatePresence initial={false}>
          {members.map((mb) => {
            const self = mb.account_id === account.id;
            const canManage = !self && rank[mb.role] < rank[my] && roles.length > 0;
            return (
              <m.li
                key={mb.account_id}
                layout
                initial={{ opacity: 0 }}
                animate={{ opacity: 1 }}
                exit={{ opacity: 0, height: 0, paddingTop: 0, paddingBottom: 0 }}
              >
                <span className="avatar" aria-hidden="true">
                  {mb.name.slice(0, 1).toUpperCase()}
                </span>
                <span className="member-name">
                  {mb.name}
                  <span className="muted"> {mb.email}</span>
                  {mb.custom_role && <span className="role-chip">{mb.custom_role.name}</span>}
                </span>
                <span className="member-actions">
                  {canManage ? (
                    <>
                      <select
                        aria-label={`${t.changeRoleFor}: ${mb.name}`}
                        value={mb.role}
                        onChange={(e) => run(() => api.changeRole(orbit.id, mb.account_id, e.target.value as Role))}
                      >
                        {[mb.role, ...roles.filter((r) => r !== mb.role)].map((r) => (
                          <option key={r} value={r}>
                            {t.role[r]}
                          </option>
                        ))}
                      </select>
                      {assignable.length > 0 && (
                        <select
                          aria-label={`${rt.assignFor}: ${mb.name}`}
                          value={mb.custom_role_id ?? ""}
                          onChange={(e) => run(() => api.assignRole(orbit.id, mb.account_id, e.target.value))}
                        >
                          <option value="">{rt.plain}</option>
                          {assignable.map((r) => (
                            <option key={r.id} value={r.id}>
                              {r.name}
                            </option>
                          ))}
                        </select>
                      )}
                      {my === "owner" && (
                        <button className="btn-text" onClick={() => setTransferTo(mb.account_id)}>
                          {at.transfer}
                        </button>
                      )}
                      <button className="btn-text" onClick={() => run(() => api.removeMember(orbit.id, mb.account_id))}>
                        {t.remove}
                      </button>
                    </>
                  ) : (
                    <span className="orbit-row-role">{t.role[mb.role]}</span>
                  )}
                </span>
                {transferTo === mb.account_id && (
                  <p className="transfer-ask" role="alertdialog" aria-label={at.transfer}>
                    <span>{at.transferAsk(mb.name)}</span>
                    <button
                      className="btn btn-primary btn-small"
                      onClick={() =>
                        run(async () => {
                          await api.transferOwner(orbit.id, mb.account_id);
                          setTransferTo(null);
                        })
                      }
                    >
                      {at.transferDo}
                    </button>
                    <button className="btn btn-quiet btn-small" onClick={() => setTransferTo(null)}>
                      {at.cancel}
                    </button>
                  </p>
                )}
              </m.li>
            );
          })}
        </AnimatePresence>
      </ul>

      {roles.length > 0 && <InviteForm orbitId={orbit.id} roles={roles} mail={serverMail === true} onCreated={onChanged} />}

      {canEditRoles && <Roles orbit={orbit} roles={custom} items={items} onChanged={onChanged} />}

      {invites.length > 0 && (
        <>
          <h3>{t.pendingInvites}</h3>
          <ul className="members">
            {invites.map((inv) => (
              <li key={inv.id}>
                <span className="avatar avatar-pending" aria-hidden="true" />
                <span className="member-name">
                  {inv.email}
                  <span className="muted">
                    {" "}
                    {t.role[inv.role]}, {t.expires} {dateFmt.format(new Date(inv.expires_at))}
                  </span>
                </span>
                <span className="member-actions">
                  {canResend(serverMail, roles.length > 0) && (
                    <button
                      className="btn-text"
                      disabled={resending === inv.id}
                      onClick={async () => {
                        setResending(inv.id);
                        setResent(null);
                        setError(null);
                        try {
                          setResent({ email: inv.email, res: await api.resendInvite(orbit.id, inv.id) });
                          onChanged();
                        } catch (e) {
                          setError(e instanceof ApiError && e.code === "rate_limited" ? it.resendLimited : errorText(t, e));
                        } finally {
                          setResending(null);
                        }
                      }}
                    >
                      {resending === inv.id ? it.resending : it.resend}
                    </button>
                  )}
                  <button className="btn-text" onClick={() => run(() => api.revokeInvite(orbit.id, inv.id))}>
                    {t.revoke}
                  </button>
                </span>
              </li>
            ))}
          </ul>
          {resent && <InviteNotice email={resent.email} res={resent.res} again />}
        </>
      )}

      <button
        className="btn-text leave"
        onClick={() =>
          run(async () => {
            await api.removeMember(orbit.id, account.id);
            onLeft();
          })
        }
      >
        {t.leave}
      </button>
    </>
  );
}

function InviteForm({ orbitId, roles, mail, onCreated }: { orbitId: string; roles: Role[]; mail: boolean; onCreated: () => void }) {
  const { t } = useI18n();
  const it = useInviteText();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [done, setDone] = useState<{ email: string; res: InviteResult } | null>(null);

  async function submit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    const form = e.currentTarget;
    const f = new FormData(form);
    setBusy(true);
    setError(null);
    setDone(null);
    try {
      const email = String(f.get("email") ?? "").trim();
      const res = await api.createInvite(orbitId, email, f.get("role") as Role);
      setDone({ email, res });
      form.reset();
      onCreated();
    } catch (err) {
      setError(errorText(t, err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <form className="invite-form" onSubmit={submit} noValidate>
      <h3>{t.inviteTitle}</h3>
      <div className="invite-row">
        <label className="field" htmlFor="invite-email">
          <span className="field-label">{t.email}</span>
          <input id="invite-email" name="email" type="email" autoComplete="off" required />
        </label>
        <label className="field" htmlFor="invite-role">
          <span className="field-label">{t.inviteRole}</span>
          <select id="invite-role" name="role" defaultValue={roles.includes("editor") ? "editor" : roles[0]}>
            {roles.map((r) => (
              <option key={r} value={r}>
                {t.role[r]}
              </option>
            ))}
          </select>
        </label>
        <button className="btn btn-primary" type="submit" disabled={busy}>
          {mail ? it.sendButton : t.inviteSend}
        </button>
      </div>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      {done && <InviteNotice email={done.email} res={done.res} />}
    </form>
  );
}

/**
 * What happened to an invitation: mailed (the link stays one click away), or not
 * mailed (no email on this server, or it failed) and the link is there to copy.
 */
function InviteNotice({ email, res, again }: { email: string; res: InviteResult; again?: boolean }) {
  const { t } = useI18n();
  const it = useInviteText();
  const [copied, setCopied] = useState(false);
  const [shown, setShown] = useState(false);
  const outcome = inviteOutcome(res);
  const sent = outcome.kind === "sent";
  const text = sent
    ? again
      ? it.resent(email)
      : it.sent(email)
    : outcome.why === "no_mail"
      ? t.inviteLinkReady
      : outcome.why === "limited"
        ? it.limited
        : it.failed(it.why[mailFailure(outcome.code)]);
  return (
    <m.div className="invite-link" initial={{ opacity: 0, y: -4 }} animate={{ opacity: 1, y: 0 }} role="status">
      <p>{text}</p>
      {sent && (
        <button type="button" className="btn-text invite-link-toggle" aria-expanded={shown} onClick={() => setShown(!shown)}>
          {shown ? it.hideLink : it.showLink}
        </button>
      )}
      {(!sent || shown) && (
        <div className="invite-link-row">
          <input readOnly value={res.url} aria-label={t.inviteTitle} onFocus={(e) => e.currentTarget.select()} />
          <button
            type="button"
            className="btn btn-quiet"
            onClick={async () => {
              await navigator.clipboard.writeText(res.url).catch(() => undefined);
              setCopied(true);
            }}
          >
            {copied ? t.copied : t.copy}
          </button>
        </div>
      )}
    </m.div>
  );
}
