import { useEffect, useRef, useState } from "react";
import { ApiError, currentToken, refresh, request, type Orbit } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { useAuditText } from "./auditStrings";
import "./audit.css";

type Entry = {
  id: string;
  actor_id?: string;
  actor_name?: string;
  actor_email?: string;
  action: string;
  target?: string;
  target_label?: string;
  meta?: Record<string, unknown>;
  created_at: string;
};
type Page = { data: Entry[]; next: string };

const groups = [
  "account.*",
  "member.*",
  "role.*",
  "invite.*",
  "provider.*",
  "apikey.*",
  "assistant.*",
  "app.*",
  "flow.*",
  "library.*",
  "connector.*",
  "channels.*",
  "ip_policy.*",
  "knowledge_key.*",
  "file_scan.*",
];

function query(params: Record<string, string>): string {
  const q = new URLSearchParams();
  for (const [k, v] of Object.entries(params)) if (v) q.set(k, v);
  const s = q.toString();
  return s ? `?${s}` : "";
}

/** Who changed what in an orbit; admins and owners only. */
export function Audit({ orbit }: { orbit: Orbit }) {
  const { t, lang } = useI18n();
  const a = useAuditText();
  const [filter, setFilter] = useState("");
  const [rows, setRows] = useState<Entry[]>([]);
  const [next, setNext] = useState("");
  const [loading, setLoading] = useState(true);
  const [exporting, setExporting] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const seq = useRef(0);
  const base = `/api/v1/orbits/${orbit.id}/audit`;
  const stamp = new Intl.DateTimeFormat(lang, {
    day: "numeric",
    month: "short",
    hour: "2-digit",
    minute: "2-digit",
  });
  const yearStamp = new Intl.DateTimeFormat(lang, {
    day: "numeric",
    month: "short",
    year: "numeric",
    hour: "2-digit",
    minute: "2-digit",
  });
  const thisYear = new Date().getFullYear();

  const load = (before: string) => {
    const mine = ++seq.current;
    setLoading(true);
    setError(null);
    request<Page>("GET", base + query({ action: filter, before, limit: "50" })).then(
      (p) => {
        if (mine !== seq.current) return;
        setRows((old) => (before ? [...old, ...p.data] : p.data));
        setNext(p.next);
        setLoading(false);
      },
      (e) => {
        if (mine !== seq.current) return;
        setError(errorText(t, e));
        setLoading(false);
      },
    );
  };
  useEffect(() => load(""), [orbit.id, filter]); // eslint-disable-line react-hooks/exhaustive-deps

  async function exportCsv() {
    setExporting(true);
    setError(null);
    try {
      const get = () =>
        fetch(base + "/export" + query({ action: filter }), {
          headers: { Authorization: `Bearer ${currentToken() ?? ""}` },
        });
      let res = await get();
      if (res.status === 401 && (await refresh())) res = await get();
      if (!res.ok) {
        const body = await res.json().catch(() => null);
        throw new ApiError(res.status, body?.error?.code ?? "unknown", body?.error?.message ?? res.statusText);
      }
      const url = URL.createObjectURL(await res.blob());
      const link = document.createElement("a");
      link.href = url;
      link.download =
        /filename="([^"]+)"/.exec(res.headers.get("Content-Disposition") ?? "")?.[1] ?? "mercury-audit.csv";
      document.body.appendChild(link);
      link.click();
      link.remove();
      setTimeout(() => URL.revokeObjectURL(url), 10000);
    } catch (e) {
      setError(errorText(t, e));
    } finally {
      setExporting(false);
    }
  }

  const when = (iso: string) => {
    const d = new Date(iso);
    return (d.getFullYear() === thisYear ? stamp : yearStamp).format(d);
  };
  const details = (e: Entry) =>
    e.meta
      ? Object.entries(e.meta)
          .map(([k, v]) => `${k}: ${typeof v === "object" ? JSON.stringify(v) : String(v)}`)
          .join(" · ")
      : "";

  return (
    <div className="audit">
      <p className="section-lead">{a.lead}</p>
      <div className="audit-bar">
        <label className="audit-filter">
          <span className="field-label">{a.filter}</span>
          <select value={filter} onChange={(e) => setFilter(e.target.value)}>
            <option value="">{a.all}</option>
            {groups.map((g) => (
              <option key={g} value={g}>
                {a.groups[g] ?? g}
              </option>
            ))}
          </select>
        </label>
        <button
          className="btn btn-quiet"
          onClick={exportCsv}
          disabled={exporting || rows.length === 0}
          title={a.exportHint}
        >
          {exporting ? a.exporting : a.exportCsv}
        </button>
      </div>

      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}

      {rows.length > 0 && (
        <ol className="audit-list">
          <li className="audit-row audit-head" aria-hidden="true">
            <span>{a.when}</span>
            <span>{a.who}</span>
            <span>{a.what}</span>
            <span>{a.target}</span>
          </li>
          {rows.map((e) => (
            <li key={e.id} className="audit-row">
              <time dateTime={e.created_at} className="audit-when">
                {when(e.created_at)}
              </time>
              <span className="audit-who">
                {e.actor_name || e.actor_email ? (
                  <>
                    {e.actor_name}
                    {e.actor_email && <span className="muted"> {e.actor_email}</span>}
                  </>
                ) : (
                  <span className="muted">{a.system}</span>
                )}
              </span>
              <span className="audit-what">
                {a.actions[e.action] ?? e.action}
                <span className="audit-code">{e.action}</span>
              </span>
              <span className="audit-target">
                {e.target_label || e.target}
                {details(e) && <span className="audit-code">{details(e)}</span>}
              </span>
            </li>
          ))}
        </ol>
      )}
      {!loading && rows.length === 0 && !error && <p className="muted">{filter ? a.emptyFiltered : a.empty}</p>}
      {loading && (
        <p className="muted" aria-live="polite">
          {a.loading}
        </p>
      )}
      {next && !loading && (
        <button className="btn btn-quiet audit-more" onClick={() => load(next)}>
          {a.more}
        </button>
      )}
    </div>
  );
}
