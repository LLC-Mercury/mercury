import { useEffect, useId, useMemo, useState } from "react";
import { api } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { ENV_TYPES, envIssues, envPayload, newEnvName, systemVarsFor, withType, MAX_ENV, type EnvType, type EnvVar } from "./envModel";
import { useEnvText } from "./envStrings";

/**
 * The Environment panel of the flow editor: two tabs. "Environment variables"
 * edits the draft's variables (string, number, secret); "System variables"
 * lists the read-only {{sys.*}} values with their meaning.
 *
 * Props: orbitId, flowId, kind ("flow" or "chat": chat flows have more system
 * variables), canEdit; env is the draft's variables as the server last sent
 * them (secrets masked); beforeSave runs first so a pending graph autosave
 * does not clash with the revision the change bumps (return false to stop);
 * onSaved gets the stored variables and the new draft revision; onClose.
 * Shown from the toolbar of the flow editor.
 */
export function EnvPanel(props: {
  orbitId: string;
  flowId: string;
  kind: string;
  canEdit: boolean;
  env: EnvVar[];
  beforeSave?: () => Promise<boolean>;
  onSaved: (env: EnvVar[], revision: number) => void;
  onClose: () => void;
}) {
  const { orbitId, flowId, kind, canEdit, env, beforeSave, onSaved, onClose } = props;
  const { t } = useI18n();
  const e = useEnvText();
  const [tab, setTab] = useState<"env" | "sys">("env");
  const [rows, setRows] = useState<EnvVar[]>(env);
  // Rows whose secret is being replaced (by key: the row's id, or its index for a new row).
  const [replacing, setReplacing] = useState<Set<number>>(new Set());
  const [state, setState] = useState<"idle" | "saving" | "saved">("idle");
  const [error, setError] = useState<string | null>(null);
  const [touched, setTouched] = useState(false);
  const tabId = useId();

  // A change from outside (someone else saved, a version was restored) replaces the rows unless they are being edited.
  useEffect(() => {
    if (!touched) setRows(env);
  }, [env, touched]);

  const issues = useMemo(() => envIssues(rows), [rows]);
  const issueOf = (i: number) => issues.find((x) => x.index === i);
  const listIssue = issues.find((x) => x.index === -1);

  const edit = (i: number, patch: Partial<EnvVar>) => {
    setRows((cur) => cur.map((r, k) => (k === i ? { ...r, ...patch } : r)));
    setTouched(true);
    setState("idle");
  };

  const save = async () => {
    setError(null);
    setState("saving");
    try {
      if (beforeSave && !(await beforeSave())) {
        setState("idle");
        return;
      }
      const out = await api.saveFlowEnv(orbitId, flowId, envPayload(rows));
      onSaved(out.env, out.revision);
      setRows(out.env);
      setReplacing(new Set());
      setTouched(false);
      setState("saved");
    } catch (err) {
      setError(errorText(t, err));
      setState("idle");
    }
  };

  return (
    <div className="flow-pop env-panel" role="dialog" aria-label={e.title}>
      <div className="env-head">
        <div className="env-tabs" role="tablist" aria-label={e.title}>
          {(["env", "sys"] as const).map((k) => (
            <button key={k} role="tab" id={`${tabId}-${k}`} aria-selected={tab === k} aria-controls={`${tabId}-panel`} className="env-tab" onClick={() => setTab(k)}>
              {k === "env" ? e.tabEnv : e.tabSys}
              {k === "env" && rows.length > 0 && <span className="tab-count">{rows.length}</span>}
            </button>
          ))}
        </div>
        <button className="btn-text" onClick={onClose}>
          {e.close}
        </button>
      </div>

      <div role="tabpanel" id={`${tabId}-panel`} aria-labelledby={`${tabId}-${tab}`} className="env-body">
        {tab === "env" ? (
          <>
            <p className="muted">{e.lead}</p>
            <p className="muted">{e.leadSecret}</p>
            <p className="field-hint">{e.draftNote}</p>
            {!canEdit && <p className="muted">{e.viewOnly}</p>}
            {rows.length === 0 && <p className="muted">{e.empty}</p>}
            <ul className="env-list">
              {rows.map((r, i) => {
                const issue = issueOf(i);
                const hidden = r.type === "secret" && r.has_value && !replacing.has(i);
                return (
                  <li key={r.id ?? `new-${i}`} className="env-row">
                    <label className="field env-name">
                      <span className="field-label">{e.name}</span>
                      <input
                        className="mono"
                        value={r.name}
                        readOnly={!canEdit}
                        maxLength={64}
                        spellCheck={false}
                        aria-invalid={issue?.code === "bad_name" || issue?.code === "duplicate" || undefined}
                        onChange={(ev) => edit(i, { name: ev.target.value })}
                      />
                    </label>
                    <label className="field env-type">
                      <span className="field-label">{e.type}</span>
                      <select value={r.type} disabled={!canEdit} onChange={(ev) => edit(i, withType(r, ev.target.value as EnvType))}>
                        {ENV_TYPES.map((k) => (
                          <option key={k} value={k}>
                            {e.types[k]}
                          </option>
                        ))}
                      </select>
                    </label>
                    <div className="field env-value">
                      <span className="field-label">{e.value}</span>
                      {hidden ? (
                        <div className="env-secret">
                          <span className="env-masked" aria-label={e.secretSet}>
                            ••••••••
                          </span>
                          {canEdit && (
                            <button type="button" className="btn-text" onClick={() => setReplacing(new Set(replacing).add(i))}>
                              {e.secretReplace}
                            </button>
                          )}
                        </div>
                      ) : (
                        <div className="env-secret">
                          <input
                            type={r.type === "secret" ? "password" : "text"}
                            autoComplete="off"
                            value={r.value}
                            readOnly={!canEdit}
                            placeholder={r.type === "secret" ? (r.has_value ? e.secretNew : e.secretEmpty) : undefined}
                            aria-invalid={issue?.code === "bad_number" || undefined}
                            onChange={(ev) => edit(i, { value: ev.target.value })}
                          />
                          {r.type === "secret" && r.has_value && canEdit && (
                            <button
                              type="button"
                              className="btn-text"
                              onClick={() => {
                                const next = new Set(replacing);
                                next.delete(i);
                                setReplacing(next);
                                edit(i, { value: "" });
                              }}
                            >
                              {e.secretKeep}
                            </button>
                          )}
                        </div>
                      )}
                    </div>
                    {canEdit && (
                      <button
                        type="button"
                        className="btn-text env-remove"
                        aria-label={`${e.remove}: ${r.name}`}
                        onClick={() => {
                          setRows((cur) => cur.filter((_, k) => k !== i));
                          setReplacing(new Set());
                          setTouched(true);
                          setState("idle");
                        }}
                      >
                        {e.remove}
                      </button>
                    )}
                    {issue && issue.code !== "too_many" && (
                      <p className="form-error env-issue" role="alert">
                        {e.issues[issue.code]}
                      </p>
                    )}
                  </li>
                );
              })}
            </ul>
            {listIssue && (
              <p className="form-error" role="alert">
                {e.issues[listIssue.code]}
              </p>
            )}
            {error && (
              <p className="form-error" role="alert">
                {error}
              </p>
            )}
            {canEdit && (
              <div className="env-actions">
                <button
                  type="button"
                  className="btn btn-quiet"
                  disabled={rows.length >= MAX_ENV}
                  onClick={() => {
                    setRows((cur) => [...cur, { name: newEnvName(cur), type: "string", value: "" }]);
                    setTouched(true);
                    setState("idle");
                  }}
                >
                  + {e.add}
                </button>
                <button type="button" className="btn btn-primary" disabled={state === "saving" || issues.length > 0 || !touched} onClick={save}>
                  {state === "saving" ? e.saving : e.save}
                </button>
                {state === "saved" && (
                  <span role="status" className="muted">
                    {e.saved}
                  </span>
                )}
              </div>
            )}
          </>
        ) : (
          <>
            <p className="muted">{e.sysLead}</p>
            <ul className="env-sys">
              {systemVarsFor(kind).map((s) => (
                <li key={s.name}>
                  <code className="mono">{`{{sys.${s.name}}}`}</code>
                  <span className="env-sys-type">{e.sysTypes[s.type]}</span>
                  {s.chatOnly && <span className="env-sys-type">{e.sysChatOnly}</span>}
                  {s.legacy && <span className="env-sys-type">{e.sysLegacy}</span>}
                  <p className="muted">{e.sysDesc[s.name]}</p>
                </li>
              ))}
            </ul>
          </>
        )}
      </div>
    </div>
  );
}
