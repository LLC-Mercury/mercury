import { m } from "motion/react";
import { useEffect, useState } from "react";
import { api, type Account, type InvitePreview, type Orbit } from "../api";
import { OrbitGlyph } from "../components/OrbitGlyph";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { Auth } from "./Auth";

/** /invite/<token>: shows who invites you where, then joins after sign-in. */
export function InvitePage(props: {
  token: string;
  account: Account | null;
  allowSignup: boolean;
  onSignedIn: (a: Account) => void;
  onJoined: (o: Orbit) => void;
  onDismiss: () => void;
}) {
  const { token, account, allowSignup, onSignedIn, onJoined, onDismiss } = props;
  const { t } = useI18n();
  const [preview, setPreview] = useState<InvitePreview | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    api.previewInvite(token).then(setPreview, (e) => setError(errorText(t, e)));
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [token]);

  const accept = async () => {
    setBusy(true);
    setError(null);
    try {
      onJoined(await api.acceptInvite(token));
    } catch (e) {
      setError(errorText(t, e));
      setBusy(false);
    }
  };

  if (!account && preview) {
    return (
      <>
        <section className="invite-banner" aria-live="polite">
          <p>
            <strong>{preview.inviter_name}</strong> {t.invitedTo} <strong>{preview.orbit_name}</strong>. {t.signInToAccept}
          </p>
        </section>
        <Auth allowSignup={allowSignup} onSignedIn={onSignedIn} presetEmail={preview.email} invite />
      </>
    );
  }

  return (
    <main className="invite-page">
      <m.div className="invite-card" initial={{ opacity: 0, y: 8 }} animate={{ opacity: 1, y: 0 }}>
        {preview && (
          <>
            <OrbitGlyph id={preview.orbit_name} size={72} />
            <h1>{preview.orbit_name}</h1>
            <p>
              {preview.inviter_name} {t.invitedTo}.
            </p>
            <dl>
              <dt>{t.inviteAs}</dt>
              <dd>{t.role[preview.role]}</dd>
              <dt>{t.inviteFor}</dt>
              <dd>{preview.email}</dd>
            </dl>
          </>
        )}
        {error && (
          <p className="form-error" role="alert">
            {error}
          </p>
        )}
        <div className="row-actions">
          {preview && account && (
            <button className="btn btn-primary" onClick={accept} disabled={busy}>
              {busy ? t.accepting : t.acceptInvite}
            </button>
          )}
          <button className="btn btn-quiet" onClick={onDismiss}>
            {t.goHome}
          </button>
        </div>
      </m.div>
    </main>
  );
}
