import { m } from "motion/react";
import { useCallback, useEffect, useRef, useState } from "react";
import { ApiError } from "../api";
import type { VarSpec } from "../components/VarForm";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { MAX_BATCH_ROWS, canResume, parseBatchCsv, templateCsv, unfinishedRows, type CsvResult } from "./textGenForm";
import { useTextGenText, type TextGenText } from "./textGenStrings";
import { pollBatch } from "./pollBatch";
import type { BatchInfo, BatchProgress } from "./textGenApi";

/** What the batch tab needs from the server. */
export type BatchClient = {
  batches: () => Promise<{ data: BatchInfo[] }>;
  startBatch: (fileName: string, csv: string) => Promise<BatchProgress>;
  batch: (id: string) => Promise<BatchProgress>;
  stopBatch: (id: string) => Promise<void>;
  /** Runs the rows that are not done of a stopped or interrupted batch; absent: no "run the rest" action. */
  resumeBatch?: (id: string) => Promise<BatchProgress>;
  results: (id: string) => Promise<{ text: string; name: string }>;
  /** The CSV template of the form this client runs; absent: made in the browser from the form. */
  template?: () => Promise<{ text: string; name: string }>;
};

function save(name: string, text: string) {
  const a = document.createElement("a");
  a.href = URL.createObjectURL(new Blob([text], { type: "text/csv;charset=utf-8" }));
  a.download = name;
  a.click();
  setTimeout(() => URL.revokeObjectURL(a.href), 1000);
}

/** The sentence for a refused CSV: the file as the browser read it, or the server's reason. */
export function csvProblemText(x: TextGenText, reason: string, column?: string): string {
  const base = x.csvProblem[reason] ?? x.csvProblem.bad_csv;
  return column ? `${base} «${column}».` : base;
}

function batchErrorText(x: TextGenText, t: Parameters<typeof errorText>[0], e: unknown): string {
  if (e instanceof ApiError) {
    if (e.code === "batch_running") return x.batchRunning;
    if (e.code === "nothing_to_resume") return x.nothingToResume;
    if (e.code === "file_rejected") return `${x.fileRejected} ${x.fileRejectedReason[e.reason ?? ""] ?? ""}`.trim();
    if (e.field === "file") return csvProblemText(x, e.reason ?? "bad_csv");
  }
  return errorText(t, e);
}

const POLL_MS = 1500;

/**
 * BatchRunner runs a text generator over the rows of a CSV on the server: pick
 * a file (the columns are the form's fields), start, watch the progress, and
 * download the results. The batch keeps running if the page is closed; the
 * latest one is picked up again on return.
 */
export function BatchRunner({ specs, client, limit = MAX_BATCH_ROWS }: { specs: VarSpec[]; client: BatchClient; limit?: number }) {
  const x = useTextGenText();
  const { t } = useI18n();
  const [file, setFile] = useState<{ name: string; text: string; parsed: CsvResult } | null>(null);
  const [batch, setBatch] = useState<BatchProgress | null>(null);
  const [past, setPast] = useState<BatchInfo[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const alive = useRef(true);
  const selection = useRef(0);
  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
    };
  }, []);

  const names = specs.map((s) => s.name);
  const running = batch?.status === "running";

  const refreshPast = useCallback(() => client.batches().then((r) => alive.current && setPast(r.data), () => undefined), [client]);

  // Return to the newest batch when the tab opens, unless the person selects one.
  useEffect(() => {
    const requested = ++selection.current;
    let active = true;
    async function load() {
      const { data } = await client.batches();
      if (!active || selection.current !== requested) return;
      setPast(data);
      if (!data[0]) return;
      const newest = await client.batch(data[0].id);
      if (active && selection.current === requested) setBatch(newest);
    }
    void load().catch(() => undefined);
    return () => {
      active = false;
      selection.current++;
    };
  }, [client]);

  // A response from a previous selection must never replace the current one.
  const batchId = batch?.id;
  useEffect(() => {
    if (!batchId || !running) return;
    return pollBatch(() => client.batch(batchId), (next) => {
      setBatch((current) => current?.id === batchId && current.status === "running" ? next : current);
      if (next.status !== "running") void refreshPast();
    }, POLL_MS);
  }, [batchId, running, client, refreshPast]);

  async function pick(f: File | undefined) {
    if (!f) return;
    setError(null);
    const text = await f.text();
    const parsed = parseBatchCsv(specs, text);
    setFile({ name: f.name, text, parsed });
    if (!parsed.ok) setError(csvProblemText(x, parsed.reason, parsed.column));
  }

  async function start() {
    if (!file || !file.parsed.ok) return;
    const requested = ++selection.current;
    setBusy(true);
    setError(null);
    try {
      const started = await client.startBatch(file.name, file.text);
      if (requested === selection.current) setBatch(started);
      setFile(null);
      void refreshPast();
    } catch (e) {
      setError(batchErrorText(x, t, e));
    } finally {
      setBusy(false);
    }
  }

  async function resume() {
    if (!batch || !client.resumeBatch) return;
    const requested = ++selection.current;
    setBusy(true);
    setError(null);
    try {
      const resumed = await client.resumeBatch(batch.id);
      if (requested === selection.current) setBatch(resumed);
      void refreshPast();
    } catch (e) {
      setError(batchErrorText(x, t, e));
    } finally {
      setBusy(false);
    }
  }

  async function downloadTemplate() {
    if (!client.template) return save("template.csv", templateCsv(specs));
    try {
      const r = await client.template();
      save(r.name, r.text);
    } catch (e) {
      setError(batchErrorText(x, t, e));
    }
  }

  async function open(id: string) {
    const requested = ++selection.current;
    try {
      const opened = await client.batch(id);
      if (requested === selection.current) setBatch(opened);
    } catch (e) {
      if (requested === selection.current) setError(batchErrorText(x, t, e));
    }
  }

  async function download() {
    if (!batch) return;
    try {
      const r = await client.results(batch.id);
      save(r.name, r.text);
    } catch (e) {
      setError(batchErrorText(x, t, e));
    }
  }

  const columns = batch?.columns ?? [];
  const finished = batch ? batch.done : 0;
  const statusNote = !batch || running ? null : batch.status === "done" ? x.batchDone : batch.status === "stopped" ? x.batchStopped : x.batchInterrupted;

  return (
    <div className="public-batch textgen-batch">
      <p className="muted">{x.batchHint(names.join(", "), limit)}</p>
      <div className="access-actions">
        <button type="button" className="btn btn-quiet" onClick={() => void downloadTemplate()}>
          {x.template}
        </button>
        <label className="btn btn-quiet file-pick">
          {x.chooseCsv}
          <input type="file" accept=".csv,text/csv,text/plain" disabled={running || busy} onChange={(e) => void pick(e.target.files?.[0])} />
        </label>
        {file?.parsed.ok && (
          <>
            <span className="muted">
              {file.name}: {x.rows(file.parsed.rows.length)}
            </span>
            <button type="button" className="btn btn-primary" disabled={busy || running} onClick={() => void start()}>
              {x.startBatch}
            </button>
          </>
        )}
      </div>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}

      {batch && (
        <>
          <div className="access-actions">
            <span className="muted">{batch.file_name}</span>
            {running && (
              <button type="button" className="btn btn-quiet" onClick={() => void client.stopBatch(batch.id).catch((e) => setError(batchErrorText(x, t, e)))}>
                {x.stopBatch}
              </button>
            )}
            {client.resumeBatch && !running && canResume(batch) && (
              <button type="button" className="btn btn-primary" disabled={busy} onClick={() => void resume()}>
                {x.resumeBatch(unfinishedRows(batch))}
              </button>
            )}
            {batch.done > 0 && (
              <button type="button" className="btn btn-quiet" onClick={() => void download()}>
                {x.downloadResults}
              </button>
            )}
          </div>
          <div className="batch-progress" role="progressbar" aria-valuemin={0} aria-valuemax={batch.total} aria-valuenow={finished} aria-label={x.progress(finished, batch.total)}>
            <m.span className="batch-bar" animate={{ width: `${(finished / Math.max(batch.total, 1)) * 100}%` }} transition={{ type: "spring", stiffness: 120, damping: 24 }} />
            <span className="batch-label">
              {x.progress(finished, batch.total)}
              {batch.failed > 0 ? `, ${x.failedCount(batch.failed)}` : ""}
              {statusNote ? `. ${statusNote}` : ""}
            </span>
          </div>
          <div className="batch-table-wrap">
            <table className="batch-table">
              <thead>
                <tr>
                  <th>#</th>
                  {columns.map((c) => (
                    <th key={c}>{c}</th>
                  ))}
                  <th>{x.result}</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {batch.rows.slice(0, 100).map((r) => (
                  <tr key={r.index}>
                    <td className="muted">{r.index + 1}</td>
                    {columns.map((c) => (
                      <td key={c}>{r.inputs[c]}</td>
                    ))}
                    <td title={r.answer}>{r.answer}</td>
                    <td data-status={r.status} title={r.error}>
                      {x.rowStatus[r.status] ?? r.status}
                      {r.error ? ` (${r.error})` : ""}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </>
      )}

      {past.length > 1 && (
        <details className="textgen-past">
          <summary>{x.previousBatches}</summary>
          <ul>
            {past.map((b) => (
              <li key={b.id}>
                <button type="button" className="btn-text" onClick={() => void open(b.id)} aria-current={batch?.id === b.id}>
                  {b.file_name || b.id.slice(0, 8)}
                </button>
                <span className="muted"> {x.progress(b.done, b.total)}</span>
              </li>
            ))}
          </ul>
        </details>
      )}
    </div>
  );
}
