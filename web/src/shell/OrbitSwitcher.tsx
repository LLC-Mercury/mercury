import { m } from "motion/react";
import { useEffect, useId, useRef, useState, type FormEvent, type ReactNode } from "react";
import { api, type Orbit } from "../api";
import { OrbitGlyph } from "../components/OrbitGlyph";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { Link, navigate, orbitPath, setQuery } from "../router";
import { Icon } from "./icons";
import { useShellText } from "./shellStrings";

export function CreateOrbit({ onCreated, onCancel }: { onCreated: (o: Orbit) => void; onCancel: () => void }) {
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

/**
 * The current orbit at the top of the sidebar. It opens the list of the
 * person's orbits and the way to make a new one. In the icon rail only the
 * glyph shows; the name stays in the accessible name.
 */
export function OrbitSwitcher(props: {
  orbits: Orbit[] | null;
  current: Orbit | null;
  rail: boolean;
  onCreated: (o: Orbit) => void;
  /** The person may invite (owners and admins): the menu offers the members tab of the settings. */
  canInvite?: boolean;
  /** Shown beside the button, as wide as it needs: the plan indicator. */
  beside?: ReactNode;
}) {
  const { orbits, current, rail, onCreated, canInvite = false, beside } = props;
  const { t } = useI18n();
  const st = useShellText();
  const [open, setOpen] = useState(false);
  const [creating, setCreating] = useState(false);
  const wrap = useRef<HTMLDivElement>(null);
  const button = useRef<HTMLButtonElement>(null);
  const popId = useId();

  const close = (refocus: boolean) => {
    setOpen(false);
    setCreating(false);
    if (refocus) button.current?.focus();
  };

  // A click outside closes it; focus leaving by Tab does too.
  useEffect(() => {
    if (!open) return;
    const away = (e: Event) => {
      if (!wrap.current?.contains(e.target as Node)) close(false);
    };
    document.addEventListener("pointerdown", away);
    return () => document.removeEventListener("pointerdown", away);
  }, [open]);

  // Land on the current orbit, so the list is read from where the person is.
  useEffect(() => {
    if (!open) return;
    const el = wrap.current?.querySelector<HTMLElement>('[aria-current="true"]') ?? wrap.current?.querySelector<HTMLElement>(".switch-row");
    el?.focus();
  }, [open]);

  const label = current ? `${current.name}, ${t.role[current.role]}` : st.switchOrbit;

  return (
    <div
      className="side-switch"
      ref={wrap}
      onKeyDown={(e) => {
        if (e.key === "Escape" && open) {
          e.stopPropagation();
          close(true);
        }
      }}
      onBlur={(e) => {
        if (open && e.relatedTarget && !wrap.current?.contains(e.relatedTarget as Node)) close(false);
      }}
    >
      <div className="switch-line">
      <button
        ref={button}
        type="button"
        className="switch-btn"
        aria-expanded={open}
        aria-controls={open ? popId : undefined}
        aria-label={`${st.switchOrbit}: ${label}`}
        title={rail ? label : current?.name}
        onClick={() => (open ? close(false) : setOpen(true))}
      >
        {current ? <OrbitGlyph id={current.id} size={32} /> : <span className="switch-blank"><Icon name="orbit" /></span>}
        {!rail && (
          <>
            <span className="switch-text">
              <span className="switch-name">{current?.name ?? t.orbits}</span>
              {current && <span className="switch-role">{t.role[current.role]}</span>}
            </span>
            <span className="switch-caret">
              <Icon name="chevrons" />
            </span>
          </>
        )}
      </button>
      {!rail && beside}
      </div>

      {open && (
        <div className="switch-pop" id={popId} role="group" aria-label={t.orbits}>
          {current && (
            <ul className="switch-actions">
              <li>
                <button
                  type="button"
                  className="switch-act"
                  onClick={() => {
                    close(false);
                    setQuery({ settings: canInvite ? "general" : "members" });
                  }}
                >
                  <Icon name="settings" />
                  <span>{st.workspaceSettings}</span>
                </button>
              </li>
              {canInvite && (
                <li>
                  <button
                    type="button"
                    className="switch-act"
                    onClick={() => {
                      close(false);
                      setQuery({ settings: "members" });
                    }}
                  >
                    <Icon name="members" />
                    <span>{st.inviteMembers}</span>
                  </button>
                </li>
              )}
            </ul>
          )}
          <ul className="switch-list">
            {orbits?.map((o) => (
              <li key={o.id}>
                <Link
                  className="switch-row"
                  to={orbitPath(o.id)}
                  title={o.name}
                  aria-current={o.id === current?.id ? "true" : undefined}
                  onClick={() => close(false)}
                >
                  <OrbitGlyph id={o.id} size={28} />
                  <span className="switch-row-text">
                    <span className="switch-name">{o.name}</span>
                    <span className="switch-role">{t.role[o.role]}</span>
                  </span>
                </Link>
              </li>
            ))}
          </ul>
          {creating ? (
            <CreateOrbit
              onCancel={() => setCreating(false)}
              onCreated={(o) => {
                onCreated(o);
                navigate(orbitPath(o.id));
                close(false);
              }}
            />
          ) : (
            <button type="button" className="switch-new" onClick={() => setCreating(true)}>
              <Icon name="plus" />
              <span>{t.newOrbit}</span>
            </button>
          )}
        </div>
      )}
    </div>
  );
}
