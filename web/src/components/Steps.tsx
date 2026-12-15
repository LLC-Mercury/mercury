import { AnimatePresence, m } from "motion/react";
import { useState } from "react";
import type { Step } from "../api";
import { useI18n } from "../i18n";

/**
 * What an agent did before answering: a thin track with one bead per step.
 * Open while the answer is being written; afterwards it folds into one line.
 */
export function Steps({ steps, live }: { steps?: Step[]; live: boolean }) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  if (!steps || steps.length === 0) return null;
  const tools = steps.filter((s) => s.kind === "tool");
  const shown = live || open;
  const names = [...new Set(tools.map((s) => s.title || s.tool))].join(", ");

  return (
    <div className="steps">
      {!live && (
        <button
          className="steps-toggle"
          aria-expanded={open}
          onClick={() => setOpen((o) => !o)}
        >
          <span className="steps-chevron" data-open={open || undefined} aria-hidden="true" />
          {t.tools.steps(tools.length)}
          {names && <span className="muted">: {names}</span>}
        </button>
      )}
      <AnimatePresence initial={false}>
        {shown && (
          <m.ol
            className="step-track"
            initial={live ? false : { opacity: 0, height: 0 }}
            animate={{ opacity: 1, height: "auto" }}
            exit={{ opacity: 0, height: 0 }}
            transition={{ duration: 0.2 }}
          >
            {steps.map((s) => (
              <StepRow key={s.id} step={s} />
            ))}
          </m.ol>
        )}
      </AnimatePresence>
    </div>
  );
}

function StepRow({ step }: { step: Step }) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);

  if (step.kind === "thought") {
    return (
      <li className="step" data-kind="thought">
        <span className="step-bead" aria-hidden="true" />
        <p className="step-thought">
          <span className="sr-only">{t.tools.thought}: </span>
          {step.text}
        </p>
      </li>
    );
  }

  const args = formatArgs(step.args);
  const status =
    step.status === "running" ? t.tools.stepRunning : step.status === "error" ? t.tools.stepFailed : "";
  return (
    <li className="step" data-kind="tool" data-status={step.status}>
      <span className="step-bead" aria-hidden="true" />
      <div className="step-body">
        <button
          className="step-head"
          aria-expanded={open}
          disabled={step.status === "running"}
          onClick={() => setOpen((o) => !o)}
        >
          <span className="step-title">{step.title || step.tool}</span>
          {step.source && <span className="muted step-source">{step.source}</span>}
          <span className="step-meta muted">
            {status}
            {step.status !== "running" && step.ms != null && (status ? ", " : "") + t.tools.duration(step.ms)}
          </span>
        </button>
        {!open && args && <code className="step-args-line">{oneLine(args)}</code>}
        <AnimatePresence initial={false}>
          {open && (
            <m.div
              className="step-detail"
              initial={{ opacity: 0, height: 0 }}
              animate={{ opacity: 1, height: "auto" }}
              exit={{ opacity: 0, height: 0 }}
              transition={{ duration: 0.18 }}
            >
              {args && (
                <>
                  <span className="step-label">{t.tools.stepArgs}</span>
                  <pre>{args}</pre>
                </>
              )}
              {step.output && (
                <>
                  <span className="step-label">{t.tools.stepOutput}</span>
                  <pre>{step.output}</pre>
                </>
              )}
            </m.div>
          )}
        </AnimatePresence>
      </div>
    </li>
  );
}

function formatArgs(args: unknown): string {
  if (args == null) return "";
  if (typeof args === "string") return args;
  if (typeof args === "object" && Object.keys(args as object).length === 0) return "";
  return JSON.stringify(args, null, 2);
}

function oneLine(s: string) {
  const flat = s.replace(/\s+/g, " ");
  return flat.length > 120 ? flat.slice(0, 119) + "…" : flat;
}
