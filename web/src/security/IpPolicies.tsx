import { useCallback, useEffect, useState, type FormEvent } from "react";
import { ApiError, type Orbit } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { entryProblem, parsePasted } from "./cidr";
import { securityApi, type IpPolicy } from "./securityApi";
import { useSecurityText } from "./securityStrings";
import "./security.css";

type Row = { cidr: string; note: string };
type Draft = { name: string; note: string; rows: Row[] };

const blank = (): Draft => ({ name: "", note: "", rows: [{ cidr: "", note: "" }] });

/**
 * IP policies of an orbit: named allowlists that apps use on their access
 * points. Admins and owners only (the server refuses everyone else). Meant for
 * the workspace settings dialog.
 */
export function IpPolicies({ orbit }: { orbit: Orbit }) {
  const { t } = useI18n();
  const s = useSecurityText().ip;
  const [list, setList] = useState<IpPolicy[] | null>(null);
  const [myIp, setMyIp] = useState("");
  const [editing, setEditing] = useState<{ id?: string; draft: Draft } | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [saved, setSaved] = useState(false);

  const load = useCallback(async () => {
    try {
      const r = await securityApi.listIpPolicies(orbit.id);
      setList(r.data);
      setMyIp(r.my_ip);
      setError(null);
    } catch (e) {
      setError(errorText(t, e));
      setList((l) => l ?? []);
    }
  }, [orbit.id, t]);

  useEffect(() => {
    void load();
  }, [load]);

  async function remove(p: IpPolicy) {
    const msg = p.used_by.length > 0 ? s.confirmDelete.replace("{n}", String(p.used_by.length)) : s.confirmDeleteUnused;
    if (!window.confirm(msg.replace("{name}", p.name))) return;
    try {
      await securityApi.deleteIpPolicy(orbit.id, p.id);
      setSaved(false);
      await load();
    } catch (e) {
      setError(errorText(t, e));
    }
  }

  return (
    <section className="sec-section" aria-labelledby="ip-title">
      <h3 id="ip-title">{s.title}</h3>
      <p className="muted">{s.lead}</p>
      {myIp && (
        <p className="sec-myip">
          <span>{s.yourIp}:</span> <code>{myIp}</code>
          <span className="field-hint"> {s.yourIpHint}</span>
        </p>
      )}
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      {saved && (
        <p className="sec-ok" role="status">
          {s.saved}
        </p>
      )}
      {list === null && <p className="muted">{s.loading}</p>}
      {list?.length === 0 && !editing && <p className="muted">{s.none}</p>}
      <ul className="sec-list">
        {list?.map((p) => (
          <li key={p.id}>
            <div className="sec-item">
              <strong>{p.name}</strong>
              <span className="muted"> · {s.entries(p.entries.length)}</span>
              {p.note && <div className="muted sec-note">{p.note}</div>}
              <div className="sec-chips" aria-label={s.usedBy}>
                {p.used_by.length === 0 ? (
                  <span className="muted">{s.unused}</span>
                ) : (
                  p.used_by.map((u) => (
                    <span key={u.app_id + u.access_point} className="sec-chip" title={s.kind[u.app_kind]}>
                      {u.app_name || u.app_id}: {s.point[u.access_point]}
                    </span>
                  ))
                )}
              </div>
            </div>
            <span className="sec-actions">
              <button
                className="btn-text"
                onClick={() => {
                  setSaved(false);
                  setEditing({ id: p.id, draft: { name: p.name, note: p.note ?? "", rows: p.entries.map((e) => ({ cidr: e.cidr, note: e.note ?? "" })) } });
                }}
              >
                {s.edit}
              </button>
              <button className="btn-text" onClick={() => void remove(p)}>
                {s.delete}
              </button>
            </span>
          </li>
        ))}
      </ul>

      {editing ? (
        <PolicyForm
          key={editing.id ?? "new"}
          draft={editing.draft}
          myIp={myIp}
          onCancel={() => setEditing(null)}
          onSave={async (d) => {
            const body = {
              name: d.name.trim(),
              note: d.note.trim(),
              entries: d.rows.map((r) => ({ cidr: r.cidr.trim(), note: r.note.trim() || undefined })),
            };
            if (editing.id) await securityApi.updateIpPolicy(orbit.id, editing.id, body);
            else await securityApi.createIpPolicy(orbit.id, body);
            setEditing(null);
            setSaved(true);
            await load();
          }}
        />
      ) : (
        <button
          className="btn btn-quiet"
          onClick={() => {
            setSaved(false);
            setEditing({ draft: blank() });
          }}
        >
          {s.newPolicy}
        </button>
      )}
    </section>
  );
}

function PolicyForm(props: { draft: Draft; myIp: string; onCancel: () => void; onSave: (d: Draft) => Promise<void> }) {
  const { t } = useI18n();
  const s = useSecurityText().ip;
  const [d, setD] = useState<Draft>(props.draft);
  const [busy, setBusy] = useState(false);
  const [tried, setTried] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [serverRows, setServerRows] = useState<Record<number, string>>({});
  const [pasting, setPasting] = useState(false);
  const [pasted, setPasted] = useState("");

  const problem = (r: Row, i: number): string | null => {
    if (serverRows[i]) return serverRows[i];
    const p = entryProblem(r.cidr);
    return p ? s.problems[p] : null;
  };
  const setRow = (i: number, patch: Partial<Row>) => {
    setServerRows({});
    setD((x) => ({ ...x, rows: x.rows.map((r, j) => (j === i ? { ...r, ...patch } : r)) }));
  };
  const addRows = (rows: Row[]) =>
    setD((x) => {
      const kept = x.rows.filter((r) => r.cidr.trim() !== "" || r.note.trim() !== "");
      return { ...x, rows: [...kept, ...rows] };
    });
  const nameMissing = d.name.trim() === "";
  const noEntries = d.rows.every((r) => r.cidr.trim() === "");

  async function submit(e: FormEvent) {
    e.preventDefault();
    setTried(true);
    setError(null);
    const rows = d.rows.filter((r) => r.cidr.trim() !== "" || r.note.trim() !== "");
    if (nameMissing || rows.length === 0 || rows.some((r) => entryProblem(r.cidr) !== null)) return;
    setBusy(true);
    try {
      await props.onSave({ ...d, rows });
    } catch (err) {
      if (err instanceof ApiError && err.code === "validation" && err.field?.startsWith("entries.")) {
        const idx = Number(err.field.slice("entries.".length));
        // The server may have dropped blank rows differently; point at the same row we sent.
        setServerRows({ [idx]: err.message });
        setD({ ...d, rows });
      } else if (err instanceof ApiError && err.code === "validation" && err.field === "entries") {
        setError(s.needEntry);
      } else {
        setError(errorText(t, err));
      }
      setBusy(false);
    }
  }

  return (
    <form className="sec-form" onSubmit={submit} noValidate>
      <div className="sec-grid">
        <label className="field" htmlFor="ipp-name">
          <span className="field-label">{s.name}</span>
          <input
            id="ipp-name"
            value={d.name}
            maxLength={80}
            aria-invalid={tried && nameMissing}
            onChange={(e) => setD({ ...d, name: e.target.value })}
          />
          {tried && nameMissing && <span className="form-error">{s.nameRequired}</span>}
        </label>
        <label className="field" htmlFor="ipp-note">
          <span className="field-label">{s.note}</span>
          <input id="ipp-note" value={d.note} maxLength={300} onChange={(e) => setD({ ...d, note: e.target.value })} />
          <span className="field-hint">{s.noteHint}</span>
        </label>
      </div>

      <fieldset className="sec-rows">
        <legend>{s.entriesTitle}</legend>
        {d.rows.map((r, i) => {
          const msg = tried || serverRows[i] || r.cidr.trim() !== "" ? problem(r, i) : null;
          return (
            <div className="sec-row" key={i}>
              <label className="field" htmlFor={`ipp-cidr-${i}`}>
                <span className="sr-only">{s.cidr}</span>
                <input
                  id={`ipp-cidr-${i}`}
                  value={r.cidr}
                  placeholder={s.cidrHint}
                  aria-label={s.cidr}
                  aria-invalid={msg !== null}
                  aria-describedby={msg ? `ipp-err-${i}` : undefined}
                  spellCheck={false}
                  autoComplete="off"
                  onChange={(e) => setRow(i, { cidr: e.target.value })}
                />
              </label>
              <label className="field" htmlFor={`ipp-enote-${i}`}>
                <span className="sr-only">{s.entryNote}</span>
                <input
                  id={`ipp-enote-${i}`}
                  value={r.note}
                  maxLength={100}
                  placeholder={s.entryNote}
                  aria-label={s.entryNote}
                  onChange={(e) => setRow(i, { note: e.target.value })}
                />
              </label>
              <button
                type="button"
                className="btn-text"
                aria-label={s.removeRow}
                title={s.removeRow}
                onClick={() => setD((x) => ({ ...x, rows: x.rows.length > 1 ? x.rows.filter((_, j) => j !== i) : [{ cidr: "", note: "" }] }))}
              >
                ×
              </button>
              {msg && (
                <p className="form-error sec-row-error" id={`ipp-err-${i}`} role="alert">
                  {msg}
                </p>
              )}
            </div>
          );
        })}
        {tried && noEntries && <p className="form-error">{s.needEntry}</p>}
        <div className="sec-row-actions">
          <button type="button" className="btn-text" onClick={() => setD((x) => ({ ...x, rows: [...x.rows, { cidr: "", note: "" }] }))}>
            {s.addRow}
          </button>
          {props.myIp && (
            <button type="button" className="btn-text" onClick={() => addRows([{ cidr: props.myIp, note: "" }])}>
              {s.addMine}
            </button>
          )}
          <button type="button" className="btn-text" aria-expanded={pasting} onClick={() => setPasting((v) => !v)}>
            {s.paste}
          </button>
        </div>
        {pasting && (
          <div className="sec-paste">
            <label className="field" htmlFor="ipp-paste">
              <span className="field-hint">{s.pasteHint}</span>
              <textarea id="ipp-paste" rows={4} value={pasted} spellCheck={false} onChange={(e) => setPasted(e.target.value)} />
            </label>
            <button
              type="button"
              className="btn btn-quiet"
              onClick={() => {
                addRows(parsePasted(pasted));
                setPasted("");
                setPasting(false);
              }}
            >
              {s.pasteApply}
            </button>
          </div>
        )}
      </fieldset>

      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      <div className="row-actions">
        <button className="btn btn-primary" type="submit" disabled={busy}>
          {s.save}
        </button>
        <button className="btn btn-quiet" type="button" onClick={props.onCancel}>
          {s.cancel}
        </button>
      </div>
    </form>
  );
}
