import { AnimatePresence, m } from "motion/react";
import { useEffect, useMemo, useRef, useState, type FormEvent } from "react";
import type { Orbit } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { launchApi, type AppKind, type ArchivedRange, type Day, type LogQuery, type Stats, type Turn } from "./client";
import "../moderation/moderation.css";
import { useModerationLogText } from "../moderation/moderationStrings";
import { setQuery } from "../router";
import { isRunLog, statusLabel, statusTone } from "./logModel";
import { useLaunchText } from "./strings";

type AppRef = { id: string; name: string; kind: AppKind };

/** Insights: what an orbit's apps did, the log of every answer and run, and how long it is kept. */
export function Insights({ orbit, apps }: { orbit: Orbit; apps: AppRef[] }) {
  const lt = useLaunchText();
  const [days, setDays] = useState(30);
  const [app, setApp] = useState("");
  return (
    <div className="insights">
      <div className="insights-bar">
        <div className="segmented" role="radiogroup" aria-label={lt.period}>
          {[7, 30, 90].map((d) => (
            <button key={d} role="radio" aria-checked={days === d} onClick={() => setDays(d)}>
              {lt.days(d)}
            </button>
          ))}
        </div>
        <select aria-label={lt.app} value={app} onChange={(e) => setApp(e.target.value)}>
          <option value="">{lt.allApps}</option>
          {apps.map((a) => (
            <option key={a.id} value={a.id}>
              {a.name}
            </option>
          ))}
        </select>
        <ExportMenu orbitId={orbit.id} days={days} app={app} canExport={orbit.role !== "viewer"} />
      </div>
      <Dashboard orbitId={orbit.id} days={days} app={app} onPickApp={setApp} />
      <Logs orbit={orbit} app={app} />
      <Retention orbit={orbit} />
    </div>
  );
}

/** The logs of one app: the orbit's list, fixed to this app. */
export function AppLogs({ orbit, appId, kind }: { orbit: Orbit; appId: string; kind?: AppKind }) {
  return (
    <div className="insights">
      <Logs orbit={orbit} app={appId} kind={kind} bare />
    </div>
  );
}

/** The numbers of one app, with the days picker; no app switch, since the app is fixed. */
export function AppMetrics({ orbit, appId }: { orbit: Orbit; appId: string }) {
  const lt = useLaunchText();
  const [days, setDays] = useState(30);
  return (
    <div className="insights">
      <div className="insights-bar">
        <div className="segmented" role="radiogroup" aria-label={lt.period}>
          {[7, 30, 90].map((d) => (
            <button key={d} role="radio" aria-checked={days === d} onClick={() => setDays(d)}>
              {lt.days(d)}
            </button>
          ))}
        </div>
      </div>
      <Dashboard orbitId={orbit.id} days={days} app={appId} onPickApp={() => {}} />
    </div>
  );
}

function ExportMenu({ orbitId, days, app, canExport }: { orbitId: string; days: number; app: string; canExport: boolean }) {
  const lt = useLaunchText();
  const { t } = useI18n();
  const [error, setError] = useState<string | null>(null);
  if (!canExport) return null;
  const go = (f: "csv" | "jsonl") => {
    setError(null);
    launchApi.exportLogs(orbitId, days, f, app).catch((e) => setError(errorText(t, e)));
  };
  return (
    <details className="export-menu">
      <summary className="btn btn-quiet">{lt.export}</summary>
      <div className="export-pop">
        <button className="btn-text" onClick={() => go("csv")}>
          {lt.exportCsv}
        </button>
        <button className="btn-text" onClick={() => go("jsonl")}>
          {lt.exportJsonl}
        </button>
        {error && <p className="form-error">{error}</p>}
      </div>
    </details>
  );
}

type Metric = "turns" | "users" | "cost" | "errors";

function Dashboard({ orbitId, days, app, onPickApp }: { orbitId: string; days: number; app: string; onPickApp: (id: string) => void }) {
  const lt = useLaunchText();
  const { t } = useI18n();
  const [stats, setStats] = useState<Stats | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [metric, setMetric] = useState<Metric>("turns");

  useEffect(() => {
    setError(null);
    launchApi.stats(orbitId, days, app).then(setStats, (e) => setError(errorText(t, e)));
  }, [orbitId, days, app, t]);

  if (error) {
    return (
      <p className="form-error" role="alert">
        {error}
      </p>
    );
  }
  if (!stats) return <div className="insights-tiles is-loading" aria-busy="true" />;
  const tot = stats.totals;
  const turns = tot.messages + tot.runs;
  const rated = tot.likes + tot.dislikes;
  const tiles: [Metric | null, string, string, string?][] = [
    ["turns", lt.turns, String(turns)],
    ["users", lt.users, String(tot.users)],
    ["cost", lt.cost, lt.money(tot.cost)],
    [null, lt.latency, tot.latency_ms ? lt.ms(tot.latency_ms) : "—"],
    [null, lt.satisfaction, rated ? `${Math.round((tot.likes / rated) * 100)}%` : "—", rated ? `${tot.likes} 👍  ${tot.dislikes} 👎` : lt.noRatings],
    ["errors", lt.errors, String(tot.errors), turns ? `${Math.round((tot.errors / turns) * 100)}%` : undefined],
    [null, lt.readyUsed, String(tot.annotated)],
  ];

  return (
    <section className="insights-dash" aria-label={lt.tab}>
      <div className="insights-tiles">
        {tiles.map(([id, label, value, sub]) =>
          id ? (
            <button key={label} className="insight-tile" aria-pressed={metric === id} onClick={() => setMetric(id)}>
              <span className="insight-label">{label}</span>
              <span className="insight-value">{value}</span>
              {sub && <span className="insight-sub">{sub}</span>}
            </button>
          ) : (
            <div key={label} className="insight-tile">
              <span className="insight-label">{label}</span>
              <span className="insight-value">{value}</span>
              {sub && <span className="insight-sub">{sub}</span>}
            </div>
          ),
        )}
      </div>
      {turns === 0 ? (
        <p className="access-note">{lt.emptyStats}</p>
      ) : (
        <>
          <DayChart days={stats.days} metric={metric} label={tiles.find((x) => x[0] === metric)?.[1] ?? ""} />
          {!app && stats.apps.length > 0 && <AppTable apps={stats.apps} onPick={onPickApp} />}
        </>
      )}
    </section>
  );
}

const pick = (d: Day, m: Metric) => (m === "turns" ? d.messages + d.runs : m === "users" ? d.users : m === "cost" ? d.cost : d.errors);

/** DayChart: one series of bars, one per day, with a hover readout. */
function DayChart({ days, metric, label }: { days: Day[]; metric: Metric; label: string }) {
  const lt = useLaunchText();
  const { lang } = useI18n();
  const [hover, setHover] = useState<number | null>(null);
  const wrap = useRef<HTMLDivElement>(null);
  const W = 720;
  const H = 200;
  const pad = { l: 40, r: 8, t: 12, b: 24 };
  const values = days.map((d) => pick(d, metric));
  const max = Math.max(...values, metric === "cost" ? 0.01 : 1);
  const ticks = niceTicks(max);
  const top = ticks[ticks.length - 1];
  const bw = (W - pad.l - pad.r) / days.length;
  const gap = Math.min(2, bw * 0.2);
  const y = (v: number) => pad.t + (H - pad.t - pad.b) * (1 - v / top);
  const fmt = (v: number) => (metric === "cost" ? lt.money(v) : String(v));
  const dayFmt = useMemo(() => new Intl.DateTimeFormat(lang, { day: "numeric", month: "short" }), [lang]);
  const every = Math.ceil(days.length / 8);

  return (
    <figure className="day-chart" aria-label={`${lt.perDay}: ${label}`}>
      <figcaption>
        {lt.perDay}: <strong>{label}</strong>
      </figcaption>
      <div className="day-chart-plot" ref={wrap} onMouseLeave={() => setHover(null)}>
        <svg viewBox={`0 0 ${W} ${H}`} aria-hidden="true">
          {ticks.map((v) => (
            <g key={v}>
              <line x1={pad.l} x2={W - pad.r} y1={y(v)} y2={y(v)} className="chart-grid" />
              <text x={pad.l - 6} y={y(v) + 4} className="chart-tick" textAnchor="end">
                {fmt(v)}
              </text>
            </g>
          ))}
          {values.map((v, i) => {
            const h = Math.max(0, y(0) - y(v));
            const x = pad.l + i * bw + gap / 2;
            return (
              <g key={days[i].day} onMouseEnter={() => setHover(i)}>
                <rect x={pad.l + i * bw} y={pad.t} width={bw} height={H - pad.t - pad.b} fill="transparent" />
                {v > 0 && (
                  <m.path
                    className="chart-bar"
                    data-hover={hover === i}
                    data-archived={days[i].archived ? "true" : undefined}
                    initial={false}
                    animate={{ d: barPath(x, y(0), bw - gap, h) }}
                    transition={{ type: "spring", stiffness: 160, damping: 22, delay: i * 0.008 }}
                  />
                )}
              </g>
            );
          })}
          <line x1={pad.l} x2={W - pad.r} y1={y(0)} y2={y(0)} className="chart-axis" />
          {days.map((d, i) =>
            i % every === 0 ? (
              <text key={d.day} x={pad.l + i * bw + bw / 2} y={H - 6} className="chart-tick" textAnchor="middle">
                {dayFmt.format(new Date(d.day + "T12:00:00"))}
              </text>
            ) : null,
          )}
        </svg>
        <AnimatePresence>
          {hover !== null && (
            <m.div
              className="chart-tip"
              initial={{ opacity: 0 }}
              animate={{ opacity: 1 }}
              exit={{ opacity: 0 }}
              style={{
                left: `${((pad.l + hover * bw + bw / 2) / W) * 100}%`,
                transform: `translateX(${hover < days.length * 0.15 ? "-10%" : hover > days.length * 0.85 ? "-90%" : "-50%"})`,
              }}
            >
              <span className="muted">{dayFmt.format(new Date(days[hover].day + "T12:00:00"))}</span>
              <strong>{fmt(values[hover])}</strong>
              <span className="muted">
                {lt.users}: {days[hover].users}
              </span>
              {days[hover].archived && <span className="muted">{lt.fromArchive}</span>}
            </m.div>
          )}
        </AnimatePresence>
      </div>
      <details className="chart-table">
        <summary>{lt.perDay}</summary>
        <table>
          <tbody>
            {days.map((d, i) => (
              <tr key={d.day}>
                <th>{dayFmt.format(new Date(d.day + "T12:00:00"))}</th>
                <td>{fmt(values[i])}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </details>
    </figure>
  );
}

/** A bar with 4px rounded top corners sitting on the baseline. */
function barPath(x: number, base: number, w: number, h: number): string {
  if (h <= 0) return `M${x},${base}h${w}v0h${-w}z`;
  const r = Math.min(4, w / 2, h);
  return `M${x},${base}v${-(h - r)}q0,${-r} ${r},${-r}h${w - 2 * r}q${r},0 ${r},${r}v${h - r}z`;
}

function niceTicks(max: number): number[] {
  const step0 = max / 4;
  const p = Math.pow(10, Math.floor(Math.log10(step0)));
  const step = [1, 2, 2.5, 5, 10].map((k) => k * p).find((s) => s >= step0) ?? 10 * p;
  const out: number[] = [];
  for (let v = 0; v <= max + step * 0.999; v += step) out.push(Number(v.toPrecision(6)));
  return out;
}

function AppTable({ apps, onPick }: { apps: Stats["apps"]; onPick: (id: string) => void }) {
  const lt = useLaunchText();
  const top = Math.max(...apps.map((a) => a.turns), 1);
  return (
    <table className="app-table">
      <caption>{lt.byApp}</caption>
      <thead>
        <tr>
          <th>{lt.app}</th>
          <th>{lt.turns}</th>
          <th>{lt.users}</th>
          <th>{lt.cost}</th>
          <th>{lt.satisfaction}</th>
        </tr>
      </thead>
      <tbody>
        {apps.map((a) => {
          const rated = a.likes + a.dislikes;
          return (
            <tr key={a.id}>
              <td>
                <button className="btn-text" onClick={() => onPick(a.id)}>
                  {a.name}
                </button>
                <span className="muted app-kind">{lt.kinds[a.kind]}</span>
              </td>
              <td>
                <span className="app-bar">
                  <m.span initial={{ width: 0 }} animate={{ width: `${(a.turns / top) * 100}%` }} transition={{ duration: 0.5, ease: "easeOut" }} />
                </span>
                {a.turns}
              </td>
              <td>{a.users}</td>
              <td>{lt.money(a.cost)}</td>
              <td>{rated ? `${Math.round((a.likes / rated) * 100)}%` : "—"}</td>
            </tr>
          );
        })}
      </tbody>
    </table>
  );
}

function Logs({ orbit, app, kind, bare }: { orbit: Orbit; app: string; kind?: AppKind; bare?: boolean }) {
  const runs = isRunLog(kind);
  const lt = useLaunchText();
  const mt = useModerationLogText();
  const { t, lang } = useI18n();
  const [filter, setFilter] = useState<LogQuery>({});
  const [q, setQ] = useState("");
  const [list, setList] = useState<Turn[] | null>(null);
  const [more, setMore] = useState(false);
  const [archived, setArchived] = useState<ArchivedRange | null>(null);
  const [open, setOpen] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const when = useMemo(() => new Intl.DateTimeFormat(lang, { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" }), [lang]);
  const query = { ...filter, app, q, limit: 50 };

  // The cursor is the last turn shown: its time and id, so turns sharing a millisecond are not skipped.
  const load = async (last?: Turn) => {
    setError(null);
    const before = last ? new Date(last.created_at).getTime() : undefined;
    try {
      const res = await launchApi.logs(orbit.id, { ...query, before, before_id: last?.id });
      const page = res.data;
      setList((cur) => (before ? [...(cur ?? []), ...page] : page));
      setMore(page.length === 50);
      setArchived(res.archived ?? null);
    } catch (e) {
      setError(errorText(t, e));
    }
  };
  useEffect(() => {
    const id = window.setTimeout(() => load(), q ? 300 : 0);
    return () => window.clearTimeout(id);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [orbit.id, app, q, filter.source, filter.rating, filter.status, filter.moderated]);

  return (
    <section className="insights-logs" aria-labelledby="logs-title">
      <h3 id="logs-title" className={bare ? "sr-only" : undefined}>
        {lt.logs}
      </h3>
      <div className="logs-filters">
        <input type="search" value={q} placeholder={runs ? lt.searchRuns : lt.searchLogs} aria-label={runs ? lt.searchRuns : lt.searchLogs} onChange={(e) => setQ(e.target.value)} />
        <select aria-label={lt.anySource} value={filter.source ?? ""} onChange={(e) => setFilter({ ...filter, source: e.target.value })}>
          <option value="">{lt.anySource}</option>
          {Object.entries(lt.sources).map(([k, v]) => (
            <option key={k} value={k}>
              {v}
            </option>
          ))}
        </select>
        {!runs && (
        <select aria-label={lt.anyRating} value={filter.rating ?? ""} onChange={(e) => setFilter({ ...filter, rating: e.target.value })}>
          <option value="">{lt.anyRating}</option>
          <option value="like">{lt.liked}</option>
          <option value="dislike">{lt.disliked}</option>
        </select>
        )}
        <label className="check">
          <input type="checkbox" checked={filter.status === "error"} onChange={(e) => setFilter({ ...filter, status: e.target.checked ? "error" : "" })} />
          {lt.onlyErrors}
        </label>
        <label className="check">
          <input type="checkbox" checked={filter.moderated === "1"} onChange={(e) => setFilter({ ...filter, moderated: e.target.checked ? "1" : "" })} />
          {mt.filter}
        </label>
      </div>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      {list && list.length === 0 && <p className="access-note">{runs ? lt.noRuns : lt.noLogs}</p>}
      {list && list.length > 0 && (
        <ul className="log-list" data-runs={runs || undefined}>
          {list.map((x) => (
            <li key={x.id} className="log-item" data-open={open === x.id} data-status={x.status}>
              <button className="log-row" aria-expanded={open === x.id} onClick={() => setOpen(open === x.id ? null : x.id)}>
                <span className="log-when">{when.format(new Date(x.created_at))}</span>
                {!runs && <span className="log-app">{x.app_name}</span>}
                <span className="log-q">{x.query || x.inputs || "—"}</span>
                <span className="log-flags">
                  {x.rating === 1 && <span title={lt.liked}>👍</span>}
                  {x.rating === -1 && <span title={lt.disliked}>👎</span>}
                  {x.annotated && <span className="chat-ready">{lt.readyMark}</span>}
                  {x.moderated && (
                    <span className="mod-badge" title={x.moderation_note || undefined}>
                      {mt.badge[x.moderated] ?? mt.badge.any}
                    </span>
                  )}
                  {runs ? (
                    <span className="log-status" data-tone={statusTone(x.status)}>
                      {statusLabel(lt.status, x.status)}
                    </span>
                  ) : (
                    x.status !== "done" && x.status !== "succeeded" && <span className="log-bad">{lt.status[x.status] ?? x.status}</span>
                  )}
                </span>
              </button>
              <AnimatePresence initial={false}>
                {open === x.id && (
                  <m.div className="log-detail" initial={{ height: 0, opacity: 0 }} animate={{ height: "auto", opacity: 1 }} exit={{ height: 0, opacity: 0 }}>
                    <LogDetail orbit={orbit} turn={x} />
                  </m.div>
                )}
              </AnimatePresence>
            </li>
          ))}
        </ul>
      )}
      {more && list && (
        <button className="btn btn-quiet" onClick={() => load(list[list.length - 1])}>
          {lt.more}
        </button>
      )}
      {archived && list && !more && (
        <p className="access-note" role="note">
          {lt.archivedNote(longDay(archived.from, lang), longDay(archived.through, lang))}{" "}
          <a
            className="btn-link"
            href="?settings=archive"
            onClick={(e) => {
              e.preventDefault();
              setQuery({ settings: "archive" });
            }}
          >
            {lt.openArchive}
          </a>
        </p>
      )}
    </section>
  );
}

/** A UTC day (YYYY-MM-DD) as a date for people. */
function longDay(day: string, lang: string): string {
  return new Intl.DateTimeFormat(lang, { day: "numeric", month: "long", year: "numeric", timeZone: "UTC" }).format(new Date(day + "T12:00:00Z"));
}

function LogDetail({ orbit, turn }: { orbit: Orbit; turn: Turn }) {
  const lt = useLaunchText();
  const mt = useModerationLogText();
  const { t } = useI18n();
  const [conv, setConv] = useState<Turn[] | null>(null);
  const [fix, setFix] = useState<{ question: string; answer: string } | null>(null);
  const [note, setNote] = useState<string | null>(null);
  const canEdit = orbit.role !== "viewer";

  async function save(e: FormEvent) {
    e.preventDefault();
    if (!fix) return;
    setNote(null);
    try {
      await launchApi.createAnnotation(orbit.id, turn.app_id, fix.question, fix.answer);
      setFix(null);
      setNote(lt.readyCreated);
    } catch (err) {
      setNote(errorText(t, err));
    }
  }

  const meta = [
    lt.sources[turn.source] ?? turn.source,
    !turn.user || turn.user.startsWith("v:") ? lt.anonymous : turn.user,
    turn.tokens_in + turn.tokens_out > 0 ? t.tokens(turn.tokens_in, turn.tokens_out) : "",
    turn.cost != null ? lt.money(turn.cost) : "",
    turn.latency_ms ? lt.ms(turn.latency_ms) : "",
  ].filter(Boolean);

  return (
    <div className="log-body">
      {turn.inputs && (
        <p className="log-inputs">
          <span className="muted">{lt.inputs}: </span>
          {turn.inputs}
        </p>
      )}
      {turn.query && <p className="chat-query">{turn.query}</p>}
      <div className={`chat-answer status-${turn.status}`}>{turn.answer || turn.error}</div>
      {turn.comment && <p className="log-comment">“{turn.comment}”</p>}
      {(turn.moderated || turn.moderation_note) && (
        <p className="muted log-moderation">
          {turn.moderated ? mt.badge[turn.moderated] : mt.filter}
          {turn.moderation_note ? `: ${turn.moderation_note}` : ""}
        </p>
      )}
      <p className="chat-meta">{meta.join(", ")}</p>
      <div className="access-actions">
        {turn.conversation_id && !conv && (
          <button className="btn-text" onClick={() => launchApi.conversation(orbit.id, turn.conversation_id!).then(setConv, () => undefined)}>
            {lt.conversation}
          </button>
        )}
        {canEdit && turn.kind === "assistant" && !fix && note !== lt.readyCreated && (
          <button className="btn-text" onClick={() => setFix({ question: turn.query, answer: turn.answer })}>
            {lt.makeReady}
          </button>
        )}
        {note && <span className="muted">{note}</span>}
      </div>
      {fix && (
        <form className="ready-edit" onSubmit={save}>
          <label className="field">
            <span className="field-label">{lt.question}</span>
            <input value={fix.question} maxLength={2000} onChange={(e) => setFix({ ...fix, question: e.target.value })} />
          </label>
          <label className="field">
            <span className="field-label">{lt.answer}</span>
            <textarea value={fix.answer} rows={4} maxLength={20000} autoFocus onChange={(e) => setFix({ ...fix, answer: e.target.value })} />
          </label>
          <div className="access-actions">
            <button className="btn btn-primary" disabled={!fix.question.trim() || !fix.answer.trim()}>
              {lt.save}
            </button>
            <button type="button" className="btn-text" onClick={() => setFix(null)}>
              {lt.cancel}
            </button>
          </div>
        </form>
      )}
      {conv && (
        <ol className="log-conv">
          {conv.map((c) => (
            <li key={c.id} data-current={c.id === turn.id}>
              <p className="chat-query">{c.query}</p>
              <div className="chat-answer">{c.answer || c.error}</div>
            </li>
          ))}
        </ol>
      )}
    </div>
  );
}

function Retention({ orbit }: { orbit: Orbit }) {
  const lt = useLaunchText();
  const { t } = useI18n();
  const [r, setR] = useState<{ days: number; choices: number[] } | null>(null);
  const [error, setError] = useState<string | null>(null);
  const admin = orbit.role === "owner" || orbit.role === "admin";
  useEffect(() => {
    launchApi.retention(orbit.id).then(setR, (e) => setError(errorText(t, e)));
  }, [orbit.id, t]);
  if (!r) return null;
  return (
    <section className="insights-retention">
      <label className="field">
        <span className="field-label">{lt.retention}</span>
        <select
          value={r.days}
          disabled={!admin}
          onChange={async (e) => {
            setError(null);
            try {
              setR(await launchApi.setRetention(orbit.id, Number(e.target.value)));
            } catch (err) {
              setError(errorText(t, err));
            }
          }}
        >
          {r.choices.map((d) => (
            <option key={d} value={d}>
              {d === 0 ? lt.retentionForever : lt.days(d)}
            </option>
          ))}
        </select>
        <span className="field-hint">{lt.retentionHint}</span>
      </label>
      {error && <p className="form-error">{error}</p>}
    </section>
  );
}
