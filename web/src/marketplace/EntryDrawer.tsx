import { m } from "motion/react";
import { useEffect, useMemo, useState, type FormEvent } from "react";
import type { Orbit } from "../api";
import { ApiError } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { marketApi, type Entry, type EntryDetail, type InputField, type InstallResult } from "./client";
import { tagLabels, useMarketText, type MarketText } from "./strings";

const isAdmin = (o: Orbit) => o.role === "owner" || o.role === "admin";

/** The text of an entry in the page's language. */
export const pick = (v: { ru: string; en: string }, lang: string) => (lang === "ru" ? v.ru : v.en) || v.ru;

/** The label of a tag key. */
export function useTagLabel() {
  const { lang } = useI18n();
  return (key: string) => tagLabels[lang][key] ?? key;
}

type Props = {
  orbit: Orbit;
  id: string;
  pluginsEnabled: boolean;
  onClose: () => void;
  /** Called after something was installed or updated, so the catalog refreshes. */
  onChanged: () => void;
};

/** The details of a plugin, MCP server, API or bundle, and its install form. */
export function EntryDrawer({ orbit, id, pluginsEnabled, onClose, onChanged }: Props) {
  const x = useMarketText();
  const { t, lang } = useI18n();
  const tagLabel = useTagLabel();
  const [d, setD] = useState<EntryDetail | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [secret, setSecret] = useState("");
  const [username, setUsername] = useState("");
  const [env, setEnv] = useState<Record<string, string>>({});
  const [name, setName] = useState("");
  const [extra, setExtra] = useState<InputField[]>([]);
  const [busy, setBusy] = useState<"" | "install" | "update">("");
  const [result, setResult] = useState<InstallResult | null>(null);

  useEffect(() => {
    let live = true;
    setD(null);
    setResult(null);
    marketApi.get(orbit.id, id, lang).then(
      (v) => live && setD(v),
      (e) => live && setError(errorText(t, e)),
    );
    return () => {
      live = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [orbit.id, id, lang]);

  const e: Entry | undefined = d?.entry;

  // The fields to fill in: what the draft says, what a plugin's hints list, and what the server asked for after a try.
  const fields = useMemo<InputField[]>(() => {
    if (!e) return [];
    const list: InputField[] = [...(d?.draft?.fields ?? [])];
    if (e.kind === "plugin") {
      for (const c of e.source.config ?? []) {
        list.push({ kind: "env", name: c.key, label: c.label, secret: c.secret, required: !!c.required });
      }
    }
    for (const f of extra) if (!list.some((g) => g.kind === f.kind && g.name === f.name)) list.push(f);
    return list;
  }, [e, d, extra]);

  const canInstall = e ? (e.kind === "template" ? orbit.role !== "viewer" : isAdmin(orbit)) : false;
  const pluginBlocked = e?.kind === "plugin" && !pluginsEnabled;
  const installed = e?.installed ?? null;
  const connectorLike = e ? e.kind !== "bundle" : false;
  const canUpdate = !!installed?.update_available;

  const missing = fields.some((f) => {
    if (!f.required) return false;
    const v = f.kind === "secret" ? secret : f.kind === "username" ? username : (env[f.name] ?? "");
    return v.trim() === "";
  });

  async function run(update: boolean, ev?: FormEvent) {
    ev?.preventDefault();
    if (!e) return;
    setBusy(update ? "update" : "install");
    setError(null);
    try {
      const envValues = Object.fromEntries(Object.entries(env).filter(([, v]) => v.trim() !== ""));
      const r = await marketApi.install(orbit.id, e.id, {
        lang,
        name: name.trim() || undefined,
        secret: secret || undefined,
        username: username.trim() || undefined,
        env: Object.keys(envValues).length ? envValues : undefined,
        update: update || undefined,
      });
      setResult(r);
      setSecret("");
      setEnv({});
      onChanged();
      // The detail is read again so the "installed" state is the server's.
      marketApi.get(orbit.id, e.id, lang).then(setD, () => undefined);
    } catch (err) {
      if (err instanceof ApiError && err.code === "input_required") {
        setExtra((err.extra?.fields as InputField[] | undefined) ?? []);
        setError(x.errors.input_required);
      } else if (err instanceof ApiError && x.errors[err.code]) {
        setError(x.errors[err.code]);
      } else {
        setError(errorText(t, err));
      }
    } finally {
      setBusy("");
    }
  }

  async function signIn(connectorId: string) {
    try {
      const { url } = await marketApi.oauthStart(orbit.id, connectorId);
      location.assign(url);
    } catch (err) {
      setError(errorText(t, err));
    }
  }

  const needsSignIn = result?.connector?.config.auth === "oauth" && result.connector.oauth?.needs_sign_in !== false;

  return (
    <m.aside
      className="tpl-drawer mp-drawer"
      aria-label={e ? pick(e.name, lang) : x.title}
      initial={{ x: 40, opacity: 0 }}
      animate={{ x: 0, opacity: 1 }}
      exit={{ x: 40, opacity: 0 }}
      transition={{ duration: 0.2, ease: "easeOut" }}
    >
      <div className="tpl-drawer-head">
        <span className="mp-kind" data-kind={e?.kind}>
          {e ? x.kinds[e.kind] : ""}
        </span>
        <button className="btn-icon" onClick={onClose} aria-label={x.close}>
          <svg width="18" height="18" viewBox="0 0 18 18" aria-hidden="true">
            <path d="M4 4l10 10M14 4L4 14" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" />
          </svg>
        </button>
      </div>
      {!d && !error && <p className="muted">…</p>}
      {e && (
        <div className="tpl-drawer-body">
          <h3>
            {e.icon && <span aria-hidden="true">{e.icon} </span>}
            {pick(e.name, lang)}
          </h3>
          <p>{pick(e.description, lang)}</p>
          <p className="muted mp-meta">
            {x.by(e.author)} · {x.version(e.version)} · {e.origin === "remote" && e.index ? e.index : x.origins[e.origin]}
          </p>
          {e.tags.length > 0 && (
            <p className="tpl-tags">
              {e.tags.map((g) => (
                <span key={g}>{tagLabel(g)}</span>
              ))}
            </p>
          )}

          {installed && (
            <p className="mp-state" role="status" data-update={installed.update_available || undefined}>
              <span className="mp-check" aria-hidden="true" />
              {installed.update_available ? `${x.updateAvailable}: ${x.version(installed.version)} → ${x.version(e.version)}` : x.installedAs(installed.version)}
            </p>
          )}

          {e.kind === "plugin" && (
            <>
              <h4>{x.tools}</h4>
              <ul className="tpl-list">
                {(e.source.tools ?? []).map((tool) => (
                  <li key={tool.name}>
                    <code>{tool.name}</code>
                    {tool.description && <span className="muted"> — {tool.description}</span>}
                  </li>
                ))}
              </ul>
              <h4>{x.hosts}</h4>
              <p className="mp-hosts">{(e.source.hosts ?? []).length ? (e.source.hosts ?? []).join(", ") : x.hostsNone}</p>
            </>
          )}

          {(e.kind === "mcp" || e.kind === "openapi") && d?.draft && (
            <>
              <h4>{x.needsTitle}</h4>
              <dl className="tpl-settings">
                {d.draft.config.url && (
                  <>
                    <dt>{x.address}</dt>
                    <dd className="mp-wrap">{d.draft.config.url}</dd>
                  </>
                )}
                {d.draft.config.spec_url && (
                  <>
                    <dt>{x.spec}</dt>
                    <dd className="mp-wrap">{d.draft.config.spec_url}</dd>
                  </>
                )}
                {d.draft.config.command && (
                  <>
                    <dt>{x.command}</dt>
                    <dd className="mp-wrap">
                      <code>{[d.draft.config.command, ...(e.source.args ?? [])].join(" ")}</code>
                    </dd>
                  </>
                )}
                <dt>{x.access}</dt>
                <dd>{x.auth[d.draft.config.auth ?? "none"] ?? d.draft.config.auth}</dd>
              </dl>
            </>
          )}

          {e.kind === "bundle" && (
            <>
              <h4>{x.includes}</h4>
              <ul className="mp-items">
                {(d?.items ?? []).map((it) => (
                  <li key={it.id}>
                    <span className="mp-kind" data-kind={it.kind}>
                      {it.kind ? x.kinds[it.kind] : ""}
                    </span>
                    <span>{it.name ? pick(it.name, lang) : it.id}</span>
                    {it.installed && <span className="muted">{x.alreadyHave}</span>}
                    {it.missing && <span className="muted">{x.missing}</span>}
                  </li>
                ))}
              </ul>
            </>
          )}

          {result ? (
            <div className="tpl-result" role="status">
              {e.kind === "bundle" ? (
                <>
                  <p>{result.status === "installed" ? x.doneBundle : x.donePartial}</p>
                  <ul className="tpl-list">
                    {(result.items ?? []).map((it) => (
                      <li key={it.id}>
                        {it.id}: {x.itemStatus[it.status] ?? it.status}
                      </li>
                    ))}
                  </ul>
                </>
              ) : (
                <>
                  <p>{result.status === "updated" ? x.doneUpdated(result.connector?.name ?? "") : x.doneConnector(result.connector?.name ?? "")}</p>
                  <p className="muted">{x.installedOpenIn}</p>
                  {needsSignIn && result.connector && (
                    <>
                      <p className="muted">{x.signInHint}</p>
                      <button className="btn btn-primary" onClick={() => signIn(result.connector!.id)}>
                        {x.signIn}
                      </button>
                    </>
                  )}
                </>
              )}
            </div>
          ) : !canInstall ? (
            <p className="muted mp-note">{e.kind === "template" ? x.needRightsTemplate : e.kind === "bundle" ? x.needRightsBundle : x.needRights}</p>
          ) : pluginBlocked ? (
            <p className="nudge">{x.pluginsOff}</p>
          ) : (
            <form className="tpl-form mp-form" onSubmit={(ev) => run(canUpdate && connectorLike, ev)}>
              {!installed && connectorLike && fields.length > 0 && <h4>{x.fillIn}</h4>}
              {!canUpdate &&
                !installed &&
                fields.map((f) => (
                  <label key={`${f.kind}:${f.name}`} className="field">
                    <span className="field-label">
                      {f.kind === "secret" ? x.secret : f.kind === "username" ? x.username : f.label || f.name}
                      {!f.required && <span className="muted"> ({x.optional})</span>}
                    </span>
                    <input
                      type={f.kind === "secret" || f.secret ? "password" : "text"}
                      autoComplete="off"
                      value={f.kind === "secret" ? secret : f.kind === "username" ? username : (env[f.name] ?? "")}
                      onChange={(ev) => {
                        const v = ev.target.value;
                        if (f.kind === "secret") setSecret(v);
                        else if (f.kind === "username") setUsername(v);
                        else setEnv((s) => ({ ...s, [f.name]: v }));
                      }}
                    />
                    {f.kind === "secret" && <span className="field-hint">{x.secretHint}</span>}
                  </label>
                ))}
              {!installed && connectorLike && (
                <label className="field">
                  <span className="field-label">{x.name}</span>
                  <input value={name} maxLength={80} onChange={(ev) => setName(ev.target.value)} placeholder={x.namePlaceholder} />
                </label>
              )}
              {canUpdate ? (
                <button className="btn btn-primary" type="submit" disabled={busy !== ""}>
                  {busy === "update" || busy === "install" ? x.updating : x.updateTo(e.version)}
                </button>
              ) : installed && connectorLike ? (
                <span className="mp-installed-badge">
                  <span className="mp-check" aria-hidden="true" />
                  {x.installed}
                </span>
              ) : (
                <button className="btn btn-primary" type="submit" disabled={busy !== "" || missing}>
                  {busy === "install" ? x.installing : x.install}
                </button>
              )}
            </form>
          )}
          {error && (
            <p className="form-error" role="alert">
              {error}
            </p>
          )}
        </div>
      )}
      {!d && error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
    </m.aside>
  );
}

export type { MarketText };
