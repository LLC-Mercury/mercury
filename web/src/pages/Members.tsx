import { AnimatePresence, m } from "motion/react";
import { useState, type FormEvent } from "react";
import { api, type Account, type Invite, type Member, type Orbit, type Role } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";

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
  onChanged: () => void;
  onLeft: () => void;
}) {
  const { orbit, account, members, invites, onChanged, onLeft } = props;
  const { t, lang } = useI18n();
  const [error, setError] = useState<string | null>(null);
  const my = orbit.role;
  const roles = grantable(my);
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
      <h3>{t.members}</h3>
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
                      <button className="btn-text" onClick={() => run(() => api.removeMember(orbit.id, mb.account_id))}>
                        {t.remove}
                      </button>
                    </>
                  ) : (
                    <span className="orbit-row-role">{t.role[mb.role]}</span>
                  )}
                </span>
              </m.li>
            );
          })}
        </AnimatePresence>
      </ul>

      {roles.length > 0 && <InviteForm orbitId={orbit.id} roles={roles} onCreated={onChanged} />}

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
                  <button className="btn-text" onClick={() => run(() => api.revokeInvite(orbit.id, inv.id))}>
                    {t.revoke}
                  </button>
                </span>
              </li>
            ))}
          </ul>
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

function InviteForm({ orbitId, roles, onCreated }: { orbitId: string; roles: Role[]; onCreated: () => void }) {
  const { t } = useI18n();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [link, setLink] = useState<string | null>(null);
  const [copied, setCopied] = useState(false);

  async function submit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    const form = e.currentTarget;
    const f = new FormData(form);
    setBusy(true);
    setError(null);
    setLink(null);
    try {
      const res = await api.createInvite(orbitId, String(f.get("email") ?? ""), f.get("role") as Role);
      setLink(res.url);
      setCopied(false);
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
          {t.inviteSend}
        </button>
      </div>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      <AnimatePresence>
        {link && (
          <m.div className="invite-link" initial={{ opacity: 0, y: -4 }} animate={{ opacity: 1, y: 0 }} exit={{ opacity: 0 }}>
            <p>{t.inviteLinkReady}</p>
            <div className="invite-link-row">
              <input readOnly value={link} aria-label={t.inviteTitle} onFocus={(e) => e.currentTarget.select()} />
              <button
                type="button"
                className="btn btn-quiet"
                onClick={async () => {
                  await navigator.clipboard.writeText(link).catch(() => undefined);
                  setCopied(true);
                }}
              >
                {copied ? t.copied : t.copy}
              </button>
            </div>
          </m.div>
        )}
      </AnimatePresence>
    </form>
  );
}
