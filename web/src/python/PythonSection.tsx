import { useCallback, useEffect, useRef, useState, type FormEvent } from "react";
import { ApiError } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { pythonApi, type PyJob, type PyPackage, type PyStatus } from "./client";
import { clampPercent, jobActive, pickJob, pollDelay, specProblem } from "./model";
import { usePythonText, type PythonText } from "./strings";
import "./python.css";

/** The operator's Python section: runtime install, libraries with the pip log, process stats. */
export function PythonSection() {
  const { t } = useI18n();
  const pt = usePythonText();
  const [status, setStatus] = useState<PyStatus | null>(null);
  const [packages, setPackages] = useState<PyPackage[]>([]);
  const [jobs, setJobs] = useState<PyJob[]>([]);
  const [chosen, setChosen] = useState<string | null>(null);
  const [log, setLog] = useState<PyJob | null>(null);
  const [error, setError] = useState<string | null>(null);

  const fail = useCallback(
    (e: unknown) => {
      if (e instanceof ApiError && e.code === "python_not_ready") return setError(pt.notReady);
      if (e instanceof ApiError && e.code === "validation" && e.field === "spec") return setError(`${pt.badSpec}: ${e.message}`);
      setError(errorText(t, e));
    },
    [t, pt],
  );

  const refresh = useCallback(async () => {
    try {
      const s = await pythonApi.status();
      setStatus(s);
      if (s.backend === "managed" && s.runtime.state !== "not_installed") {
        const [p, j] = await Promise.all([pythonApi.packages(), pythonApi.jobs()]);
        setPackages(p.data);
        setJobs(j.data);
      }
    } catch (e) {
      fail(e);
    }
  }, [fail]);

  // Ask again, soon while something is going on, rarely otherwise.
  const timer = useRef<number | undefined>(undefined);
  const latest = useRef({ status, jobs });
  latest.current = { status, jobs };
  useEffect(() => {
    let stop = false;
    const tick = async () => {
      await refresh();
      if (stop) return;
      timer.current = window.setTimeout(tick, pollDelay(latest.current.status?.runtime, latest.current.jobs));
    };
    void tick();
    return () => {
      stop = true;
      window.clearTimeout(timer.current);
    };
  }, [refresh]);

  // The log of the chosen job (or the running or newest one).
  const shown = pickJob(jobs, chosen);
  const shownId = shown?.id;
  const shownState = shown?.state;
  useEffect(() => {
    if (!shownId) {
      setLog(null);
      return;
    }
    let stop = false;
    pythonApi.job(shownId).then(
      (j) => !stop && setLog(j),
      () => {},
    );
    return () => {
      stop = true;
    };
  }, [shownId, shownState, jobs.length, status?.runtime.state]);
  // A running job's log grows: reload it while it runs.
  useEffect(() => {
    if (!shownId || !shownState || !jobActive({ state: shownState })) return;
    const h = window.setInterval(() => pythonApi.job(shownId).then(setLog, () => {}), 1500);
    return () => window.clearInterval(h);
  }, [shownId, shownState]);

  async function act(fn: () => Promise<unknown>) {
    setError(null);
    try {
      await fn();
      await refresh();
    } catch (e) {
      fail(e);
    }
  }

  const rt = status?.runtime;
  return (
    <section className="operator-block py-section" aria-labelledby="op-python">
      <h2 id="op-python">{pt.title}</h2>
      <p className="lead">{pt.lead}</p>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      {!status && !error && <p className="muted">{pt.loading}</p>}
      {status?.backend === "sidecar" && (
        <div className="py-card">
          <strong>{pt.sidecarTitle}</strong>
          <p className="muted">{pt.sidecarBody}</p>
        </div>
      )}
      {status?.backend === "managed" && rt && (
        <>
          <RuntimeCard status={status} pt={pt} onInstall={() => act(() => pythonApi.install())} />
          {rt.state === "ready" && (
            <>
              <Packages
                pt={pt}
                packages={packages}
                busy={jobs.some(jobActive)}
                onAdd={(spec) => act(async () => setChosen((await pythonApi.addPackage(spec)).job.id))}
                onRemove={(name) => act(async () => setChosen((await pythonApi.removePackage(name)).job.id))}
                onRebuild={() => act(async () => setChosen((await pythonApi.rebuild()).job.id))}
              />
              <PipLog pt={pt} jobs={jobs} shown={shown?.id} log={log} onPick={setChosen} />
              <PoolStats pt={pt} pool={status.pool} />
            </>
          )}
          <p className="muted py-safety">{pt.safety}</p>
        </>
      )}
    </section>
  );
}

function RuntimeCard({ status, pt, onInstall }: { status: PyStatus; pt: PythonText; onInstall: () => void }) {
  const rt = status.runtime;
  const step = rt.step ? (pt.steps[rt.step] ?? rt.step) : "";
  return (
    <div className="py-card" data-state={rt.state}>
      <div className="operator-bar">
        <h3>{pt.runtime}</h3>
        <span className="badge py-state">{pt.state[rt.state] ?? rt.state}</span>
      </div>
      {rt.state === "not_installed" && (
        <>
          <p className="muted">{rt.supported ? pt.notInstalledLead(rt.platform) : pt.unsupported}</p>
          {rt.offline && <p className="muted">{pt.offlineLead}</p>}
        </>
      )}
      {rt.state === "installing" && (
        <div className="py-progress">
          <progress max={100} value={clampPercent(rt.percent)} aria-label={pt.installing} />
          <span className="muted">
            {clampPercent(rt.percent)}%{step && ` · ${step}`}
          </span>
        </div>
      )}
      {rt.state === "failed" && (
        <p className="form-error" role="alert">
          {pt.failedLead} {rt.error}
        </p>
      )}
      {rt.state === "ready" && (
        <p className="muted">
          {pt.version(rt.python ?? "", rt.release)} · {rt.env ? pt.envOn : pt.envOff}
        </p>
      )}
      {(rt.state === "not_installed" || rt.state === "failed") && rt.supported && (
        <div>
          <button className="btn btn-primary" onClick={onInstall}>
            {rt.state === "failed" ? pt.retry : pt.install}
          </button>
        </div>
      )}
    </div>
  );
}

function Packages(props: {
  pt: PythonText;
  packages: PyPackage[];
  busy: boolean;
  onAdd: (spec: string) => void;
  onRemove: (name: string) => void;
  onRebuild: () => void;
}) {
  const { pt } = props;
  const [spec, setSpec] = useState("");
  const [touched, setTouched] = useState(false);
  const problem = specProblem(spec);

  function submit(e: FormEvent) {
    e.preventDefault();
    setTouched(true);
    if (problem) return;
    props.onAdd(spec.trim());
    setSpec("");
    setTouched(false);
  }

  return (
    <div className="py-card">
      <h3>{pt.packages}</h3>
      <p className="muted">{pt.packagesLead}</p>
      <form className="py-add" onSubmit={submit} noValidate>
        <label className="field">
          <span className="field-label">{pt.specLabel}</span>
          <input
            value={spec}
            placeholder={pt.specPlaceholder}
            maxLength={200}
            autoCapitalize="off"
            autoCorrect="off"
            spellCheck={false}
            aria-invalid={touched && problem !== ""}
            onChange={(e) => setSpec(e.target.value)}
          />
          {touched && problem && <span className="field-hint form-error">{pt.specProblems[problem]}</span>}
        </label>
        <button className="btn btn-primary" disabled={spec.trim() === ""}>
          {pt.add}
        </button>
      </form>
      {props.packages.length === 0 ? (
        <p className="muted">{pt.noPackages}</p>
      ) : (
        <ul className="operator-plans py-list">
          {props.packages.map((p) => (
            <li key={p.name}>
              <div>
                <strong>{p.spec}</strong>
                <p className="muted">{pt.installedVersion(p.installed)}</p>
              </div>
              <button
                className="btn-text"
                disabled={props.busy}
                onClick={() => window.confirm(pt.confirmRemove(p.name)) && props.onRemove(p.name)}
              >
                {pt.remove}
              </button>
            </li>
          ))}
        </ul>
      )}
      <div className="py-rebuild">
        <button className="btn btn-quiet" disabled={props.busy} onClick={() => window.confirm(pt.confirmRebuild) && props.onRebuild()}>
          {pt.rebuild}
        </button>
        <span className="muted">{pt.rebuildHint}</span>
      </div>
    </div>
  );
}

function PipLog(props: { pt: PythonText; jobs: PyJob[]; shown?: string; log: PyJob | null; onPick: (id: string) => void }) {
  const { pt } = props;
  return (
    <div className="py-card">
      <h3>{pt.jobs}</h3>
      {props.jobs.length === 0 ? (
        <p className="muted">{pt.noJobs}</p>
      ) : (
        <>
          <ul className="py-jobs">
            {props.jobs.map((j) => (
              <li key={j.id}>
                <button className="btn-text" aria-current={j.id === props.shown} onClick={() => props.onPick(j.id)}>
                  {pt.jobLine(pt.jobOp[j.op] ?? j.op, j.spec)}
                </button>
                <span className="badge" data-state={j.state}>
                  {pt.jobState[j.state] ?? j.state}
                </span>
              </li>
            ))}
          </ul>
          <pre className="py-log" tabIndex={0} aria-live="off">
            {props.log && props.log.id === props.shown ? props.log.log || pt.logEmpty : pt.logEmpty}
          </pre>
        </>
      )}
    </div>
  );
}

function PoolStats({ pt, pool }: { pt: PythonText; pool: PyStatus["pool"] }) {
  const cells: [string, string][] = [
    [pt.warm, `${pool.warm} / ${pool.warm_want}`],
    [pt.running, `${pool.running} / ${pool.max_runs}`],
    [pt.queued, String(pool.queued)],
    [pt.runs, String(pool.runs)],
    [pt.failed, String(pool.failed)],
    [pt.timedOut, String(pool.timed_out)],
    [pt.busy, String(pool.busy)],
    [pt.lastRun, pool.runs > 0 ? pt.ms(pool.last_run_ms) : "—"],
  ];
  return (
    <div className="py-card">
      <h3>{pt.pool}</h3>
      <p className="muted">{pt.poolLead}</p>
      <dl className="py-stats">
        {cells.map(([k, v]) => (
          <div key={k}>
            <dt>{k}</dt>
            <dd>{v}</dd>
          </div>
        ))}
      </dl>
      <p className="muted">
        {pt.limits}: {pt.limitsLine(pool.memory_mb, pool.max_runs, pool.network)}
      </p>
    </div>
  );
}
