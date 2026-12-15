import { AnimatePresence, m } from "motion/react";
import { useEffect, useRef, useState, type FormEvent } from "react";
import { api, streamOrbit, type Account, type Invite, type Member, type Orbit } from "../api";
import { Members } from "./Members";
import { OrbitGlyph } from "../components/OrbitGlyph";
import { errorText } from "../errors";
import { useI18n } from "../i18n";

export function Orbits({ account, focus }: { account: Account; focus?: string }) {
  const { t, lang } = useI18n();
  const [orbits, setOrbits] = useState<Orbit[] | null>(null);
  const [selected, setSelected] = useState<string | null>(null);
  const [creating, setCreating] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const reload = () =>
    api
      .orbits()
      .then((list) => {
        setOrbits(list);
        setSelected((s) => (s && list.some((o) => o.id === s) ? s : (list[0]?.id ?? null)));
      })
      .catch((e) => setError(errorText(t, e)));

  useEffect(() => {
    if (focus) setSelected(focus);
    reload();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  const current = orbits?.find((o) => o.id === selected) ?? null;
  const dateFmt = new Intl.DateTimeFormat(lang, { day: "numeric", month: "long", year: "numeric" });

  return (
    <main className="orbits">
      <section className="orbits-list" aria-labelledby="orbits-title">
        <h1 id="orbits-title">{t.orbits}</h1>
        <p className="lead">{t.orbitsLead}</p>
        {error && (
          <p className="form-error" role="alert">
            {error}
          </p>
        )}

        <ul className="orbit-rows">
          <AnimatePresence initial={false}>
            {orbits?.map((o) => (
              <m.li
                key={o.id}
                layout
                initial={{ opacity: 0, height: 0 }}
                animate={{ opacity: 1, height: "auto" }}
                transition={{ duration: 0.25, ease: [0.2, 0.7, 0.2, 1] }}
              >
                <button
                  className="orbit-row"
                  aria-current={o.id === selected ? "true" : undefined}
                  onClick={() => setSelected(o.id)}
                >
                  <OrbitGlyph id={o.id} />
                  <span className="orbit-row-name">{o.name}</span>
                  <span className="orbit-row-role">{t.role[o.role]}</span>
                </button>
              </m.li>
            ))}
          </AnimatePresence>
        </ul>

        {creating ? (
          <CreateOrbit
            onCancel={() => setCreating(false)}
            onCreated={(o) => {
              setOrbits((list) => [...(list ?? []), o]);
              setSelected(o.id);
              setCreating(false);
            }}
          />
        ) : (
          <button className="btn btn-quiet" onClick={() => setCreating(true)}>
            {t.newOrbit}
          </button>
        )}
      </section>

      <section className="orbit-detail" aria-live="polite">
        <AnimatePresence mode="wait">
          {current && (
            <m.div
              key={current.id}
              initial={{ opacity: 0, x: 12 }}
              animate={{ opacity: 1, x: 0 }}
              exit={{ opacity: 0, x: -12 }}
              transition={{ duration: 0.2 }}
            >
              <OrbitDetail
                orbit={current}
                account={account}
                created={dateFmt.format(new Date(current.created_at))}
                onLeft={() => {
                  setSelected(null);
                  reload();
                }}
                onRoleChanged={reload}
              />
            </m.div>
          )}
        </AnimatePresence>
      </section>
    </main>
  );
}

function CreateOrbit({ onCreated, onCancel }: { onCreated: (o: Orbit) => void; onCancel: () => void }) {
  const { t } = useI18n();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const input = useRef<HTMLInputElement>(null);
  useEffect(() => input.current?.focus(), []);

  async function submit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      onCreated(await api.createOrbit(String(new FormData(e.currentTarget).get("name") ?? "")));
    } catch (err) {
      setError(errorText(t, err));
      setBusy(false);
    }
  }

  return (
    <m.form className="create-orbit" onSubmit={submit} initial={{ opacity: 0, y: -4 }} animate={{ opacity: 1, y: 0 }}>
      <label className="field" htmlFor="orbit-name">
        <span className="field-label">{t.orbitName}</span>
        <input id="orbit-name" name="name" ref={input} maxLength={100} required />
      </label>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      <div className="row-actions">
        <button className="btn btn-primary" type="submit" disabled={busy}>
          {t.create}
        </button>
        <button className="btn btn-quiet" type="button" onClick={onCancel}>
          {t.cancel}
        </button>
      </div>
    </m.form>
  );
}

function OrbitDetail(props: { orbit: Orbit; account: Account; created: string; onLeft: () => void; onRoleChanged: () => void }) {
  const { orbit, account, created, onLeft, onRoleChanged } = props;
  const { t } = useI18n();
  const [members, setMembers] = useState<Member[]>([]);
  const [invites, setInvites] = useState<Invite[]>([]);
  const [live, setLive] = useState(false);
  const canSeeInvites = orbit.role === "owner" || orbit.role === "admin";

  const load = () => {
    api.members(orbit.id).then(setMembers).catch(() => setMembers([]));
    if (canSeeInvites) api.invites(orbit.id).then(setInvites).catch(() => setInvites([]));
    else setInvites([]);
  };

  useEffect(() => {
    load();
    const stop = streamOrbit(
      orbit.id,
      (type, data) => {
        const about = (data as { account_id?: string } | null)?.account_id;
        if (about === account.id && type === "member.removed") return onLeft();
        if (about === account.id && type === "member.updated") onRoleChanged();
        if (type === "reset" || type.startsWith("member.") || type.startsWith("invite.")) load();
      },
      setLive,
    );
    return stop;
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [orbit.id, orbit.role]);

  return (
    <>
      <div className="detail-head">
        <OrbitGlyph id={orbit.id} size={64} />
        <div>
          <h2>{orbit.name}</h2>
          <p className="muted">
            {t.created} {created}, {t.role[orbit.role].toLowerCase()}
          </p>
        </div>
        <span className={`live ${live ? "is-live" : ""}`} title={live ? t.live : t.offline}>
          <span className="live-dot" aria-hidden="true" />
          <span className="sr-only">{live ? t.live : t.offline}</span>
        </span>
      </div>

      <Members orbit={orbit} account={account} members={members} invites={invites} onChanged={load} onLeft={onLeft} />

      <p className="next-up">{t.nextUp}</p>
    </>
  );
}
