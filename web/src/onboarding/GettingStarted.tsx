import { useCallback, useEffect, useState, type MouseEvent } from "react";
import type { Orbit } from "../api";
import { Link } from "../router";
import { nextTask, percent, showCard, taskPath, type Checklist, type ChecklistState } from "./checklistModel";
import { onboardingApi } from "./onboardingApi";
import { useOnboardingText } from "./onboardingStrings";
import "./onboarding.css";

/**
 * "Первые шаги" / "Get started": a small card for the sidebar (it fits 240px)
 * with four tasks computed by the server from real data. It can be folded or
 * dismissed (kept per person and orbit on the server) and hides itself when
 * every task is done.
 *
 * Props:
 *   orbit       the current orbit (id is used for the API and the links).
 *   onNavigate  optional; called with a path instead of the router's own
 *               navigation when a task is clicked.
 *   refreshKey  optional; change it (e.g. after the user creates something)
 *               to read the state again. It is also read again when the tab
 *               regains focus.
 */
export function GettingStarted({ orbit, onNavigate, refreshKey }: { orbit: Orbit; onNavigate?: (path: string) => void; refreshKey?: unknown }) {
  const s = useOnboardingText();
  const [list, setList] = useState<Checklist | null>(null);

  const load = useCallback(() => {
    onboardingApi.get(orbit.id).then(setList, () => setList(null));
  }, [orbit.id]);

  useEffect(() => {
    setList(null);
    load();
  }, [load, refreshKey]);

  useEffect(() => {
    const onFocus = () => load();
    window.addEventListener("focus", onFocus);
    return () => window.removeEventListener("focus", onFocus);
  }, [load]);

  async function put(state: ChecklistState) {
    // Show the change at once; the server's answer replaces it.
    setList((l) => (l ? { ...l, state } : l));
    try {
      setList(await onboardingApi.set(orbit.id, state));
    } catch {
      load();
    }
  }

  if (!list || !showCard(list)) return null;
  const collapsed = list.state === "collapsed";
  const next = nextTask(list);

  return (
    <section className="gs-card" aria-label={s.title}>
      <div className="gs-head">
        <button className="gs-toggle" type="button" aria-expanded={!collapsed} title={collapsed ? s.expand : s.collapse} onClick={() => void put(collapsed ? "" : "collapsed")}>
          <span>{s.title}</span>
          <span className="gs-count">{s.progress(list.done, list.total)}</span>
        </button>
        <button className="gs-x" type="button" aria-label={s.dismiss} title={s.dismiss} onClick={() => void put("dismissed")}>
          ×
        </button>
      </div>
      <div className="gs-bar" role="progressbar" aria-valuemin={0} aria-valuemax={list.total} aria-valuenow={list.done} aria-label={s.title}>
        <span style={{ width: `${percent(list)}%` }} />
      </div>
      {!collapsed && (
        <ul className="gs-list">
          {list.tasks.map((t) => {
            const path = taskPath(orbit.id, t.id);
            const body = (
              <>
                <span className="gs-dot" aria-hidden="true">
                  {t.done ? "✓" : ""}
                </span>
                <span>
                  {s.tasks[t.id]}
                  <span className="sr-only"> — {t.done ? s.doneMark : s.todoMark}</span>
                </span>
              </>
            );
            return (
              <li key={t.id}>
                {onNavigate ? (
                  <a
                    className="gs-task"
                    href={path}
                    data-done={t.done}
                    aria-current={t.id === next ? "step" : undefined}
                    onClick={(e: MouseEvent<HTMLAnchorElement>) => {
                      if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
                      e.preventDefault();
                      onNavigate(path);
                    }}
                  >
                    {body}
                  </a>
                ) : (
                  <Link className="gs-task" to={path} data-done={t.done} aria-current={t.id === next ? "step" : undefined}>
                    {body}
                  </Link>
                )}
              </li>
            );
          })}
        </ul>
      )}
    </section>
  );
}
