import { useEffect, useMemo, useState } from "react";
import { api, type Provider } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { moderationApi, type ModerationSettings, type ModerationVerdict } from "./moderationApi";
import {
  apiUrlProblem,
  keywordProblem,
  MAX_KEYWORDS,
  MAX_KEYWORD_LEN,
  MAX_PRESET_LEN,
  parseKeywords,
  type ModerationPoint,
  type ModerationProvider,
} from "./moderationModel";
import { useModerationText } from "./moderationStrings";
import "./moderation.css";

/** Provider kinds that may offer an OpenAI-style /moderations endpoint. */
const CAN_MODERATE = new Set(["openai", "openai_compatible", "anymodel", "apilsin"]);
const SUGGESTED_MODELS = ["omni-moderation-latest", "text-moderation-latest"];

/**
 * The content moderation settings of one app: whether questions and answers
 * are checked, what checks them (keywords, a moderation model of a connected
 * provider, or your own HTTP service), the preset reply, and a box to try the
 * settings on a sample text.
 *
 * Props: orbitId, appId (the assistant or flow id); kind says which kind of
 * app it is (the API is the same for both, so it is not used yet); canEdit
 * false shows the settings read-only. The test box checks the SAVED settings.
 * Shown as a card on the Access page of an assistant and of a flow.
 */
export function ModerationCard(props: { orbitId: string; appId: string; kind: "assistant" | "flow"; canEdit: boolean }) {
  const { orbitId, appId, canEdit } = props;
  // props.kind is accepted for callers; both kinds share one API.
  const { t } = useI18n();
  const s = useModerationText();
  const [cfg, setCfg] = useState<ModerationSettings | null>(null);
  const [words, setWords] = useState("");
  const [newKey, setNewKey] = useState("");
  const [replacing, setReplacing] = useState(false);
  const [clearKey, setClearKey] = useState(false);
  const [providers, setProviders] = useState<Provider[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [state, setState] = useState<"idle" | "saving" | "saved">("idle");

  const adopt = (c: ModerationSettings) => {
    setCfg(c);
    setWords((c.keywords ?? []).join("\n"));
    setNewKey("");
    setReplacing(false);
    setClearKey(false);
  };

  useEffect(() => {
    let live = true;
    setCfg(null);
    setError(null);
    moderationApi.get(orbitId, appId).then(
      (c) => live && adopt(c),
      (e) => live && setError(errorText(t, e)),
    );
    api.providers(orbitId).then(
      (p) => live && setProviders(p.filter((x) => CAN_MODERATE.has(x.kind))),
      () => live && setProviders([]),
    );
    return () => {
      live = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [orbitId, appId]);

  const list = useMemo(() => parseKeywords(words), [words]);
  const problem = keywordProblem(list);
  const urlBad = cfg?.provider === "api" && cfg.url ? apiUrlProblem(cfg.url) : false;

  if (!cfg) {
    return error ? (
      <p className="form-error" role="alert">
        {error}
      </p>
    ) : (
      <p className="muted">{s.loading}</p>
    );
  }
  const set = (patch: Partial<ModerationSettings>) => {
    setCfg({ ...cfg, ...patch });
    setState("idle");
  };

  const save = async () => {
    setError(null);
    setState("saving");
    const body: ModerationSettings = {
      ...cfg,
      keywords: list,
      api_key: replacing ? newKey.trim() : "",
      clear_key: clearKey,
    };
    try {
      adopt(await moderationApi.save(orbitId, appId, body));
      setState("saved");
    } catch (e) {
      setError(errorText(t, e));
      setState("idle");
    }
  };

  const saveBlocked =
    !canEdit ||
    state === "saving" ||
    problem !== "" ||
    urlBad ||
    (cfg.provider === "keywords" && (cfg.input || cfg.output) && list.length === 0) ||
    (cfg.provider === "model" && (cfg.input || cfg.output) && !cfg.credential_id) ||
    (cfg.provider === "api" && (cfg.input || cfg.output) && !(cfg.url ?? "").trim());

  return (
    <div className="mod-card">
      <p className="muted">{s.lead}</p>
      {!canEdit && <p className="muted">{s.viewOnly}</p>}
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}

      <div className="mod-checks">
        <label className="mod-check">
          <input type="checkbox" checked={cfg.input} disabled={!canEdit} onChange={(e) => set({ input: e.target.checked })} />
          <span>
            <span className="field-label">{s.inputOn}</span>
            <span className="field-hint">{s.inputHint}</span>
          </span>
        </label>
        <label className="mod-check">
          <input type="checkbox" checked={cfg.output} disabled={!canEdit} onChange={(e) => set({ output: e.target.checked })} />
          <span>
            <span className="field-label">{s.outputOn}</span>
            <span className="field-hint">{s.outputHint}</span>
          </span>
        </label>
      </div>
      {!cfg.input && !cfg.output && <p className="field-hint">{s.needSomething}</p>}

      <label className="field">
        <span className="field-label">{s.provider}</span>
        <select value={cfg.provider} disabled={!canEdit} onChange={(e) => set({ provider: e.target.value as ModerationProvider })}>
          {(["keywords", "model", "api"] as const).map((p) => (
            <option key={p} value={p}>
              {s.providers[p]}
            </option>
          ))}
        </select>
      </label>

      {cfg.provider === "keywords" && (
        <label className="field">
          <span className="field-label">{s.keywords}</span>
          <textarea
            className="mod-keywords"
            value={words}
            readOnly={!canEdit}
            aria-invalid={problem !== "" || undefined}
            onChange={(e) => {
              setWords(e.target.value);
              setState("idle");
            }}
          />
          <span className="field-hint">{s.keywordsHint(MAX_KEYWORDS)}</span>
          <span className={`field-hint mod-count ${problem ? "form-error" : ""}`}>
            {problem === "many" ? s.tooMany(MAX_KEYWORDS) : problem === "long" ? s.tooLong(MAX_KEYWORD_LEN) : s.keywordsCount(list.length, MAX_KEYWORDS)}
          </span>
        </label>
      )}

      {cfg.provider === "model" && (
        <>
          {providers.length === 0 && <p className="field-hint">{s.noProvider}</p>}
          <div className="field-pair">
            <label className="field">
              <span className="field-label">{s.modelProvider}</span>
              <select value={cfg.credential_id ?? ""} disabled={!canEdit} onChange={(e) => set({ credential_id: e.target.value })}>
                <option value="" />
                {providers.map((p) => (
                  <option key={p.id} value={p.id}>
                    {p.name}
                  </option>
                ))}
              </select>
            </label>
            <label className="field">
              <span className="field-label">{s.model}</span>
              <input value={cfg.model ?? ""} list="mod-models" readOnly={!canEdit} onChange={(e) => set({ model: e.target.value })} />
              <datalist id="mod-models">
                {SUGGESTED_MODELS.map((m) => (
                  <option key={m} value={m} />
                ))}
              </datalist>
              <span className="field-hint">{s.modelHint}</span>
            </label>
          </div>
        </>
      )}

      {cfg.provider === "api" && (
        <>
          <label className="field">
            <span className="field-label">{s.url}</span>
            <input value={cfg.url ?? ""} placeholder="https://" readOnly={!canEdit} aria-invalid={urlBad || undefined} onChange={(e) => set({ url: e.target.value })} />
            <span className={`field-hint ${urlBad ? "form-error" : ""}`}>{urlBad ? s.urlBad : s.urlHint}</span>
          </label>
          <div className="field">
            <span className="field-label">{s.apiKey}</span>
            {cfg.has_key && !replacing && !clearKey ? (
              <div className="mod-key">
                <span>{s.keySet}</span>
                {canEdit && (
                  <>
                    <button type="button" className="btn btn-quiet" onClick={() => setReplacing(true)}>
                      {s.keyReplace}
                    </button>
                    <button type="button" className="btn btn-quiet" onClick={() => setClearKey(true)}>
                      {s.keyClear}
                    </button>
                  </>
                )}
              </div>
            ) : clearKey ? (
              <div className="mod-key">
                <span>{s.keyClear}</span>
                <button type="button" className="btn btn-quiet" onClick={() => setClearKey(false)}>
                  {s.keyKeep}
                </button>
              </div>
            ) : (
              <div className="mod-key">
                <input
                  type="password"
                  autoComplete="off"
                  aria-label={s.keyNew}
                  value={newKey}
                  readOnly={!canEdit}
                  onChange={(e) => {
                    setNewKey(e.target.value);
                    setReplacing(true);
                    setState("idle");
                  }}
                />
                {cfg.has_key && (
                  <button
                    type="button"
                    className="btn btn-quiet"
                    onClick={() => {
                      setReplacing(false);
                      setNewKey("");
                    }}
                  >
                    {s.keyKeep}
                  </button>
                )}
              </div>
            )}
            <span className="field-hint">{s.apiKeyHint}</span>
          </div>
        </>
      )}

      <label className="field">
        <span className="field-label">{s.preset}</span>
        <textarea
          value={cfg.preset}
          rows={2}
          maxLength={MAX_PRESET_LEN}
          placeholder={s.presetDefault}
          readOnly={!canEdit}
          onChange={(e) => set({ preset: e.target.value })}
        />
        <span className="field-hint">{s.presetHint}</span>
      </label>

      <label className="mod-check">
        <input type="checkbox" checked={cfg.fail_closed} disabled={!canEdit} onChange={(e) => set({ fail_closed: e.target.checked })} />
        <span>
          <span className="field-label">{s.failClosed}</span>
          <span className="field-hint">{s.failClosedHint}</span>
        </span>
      </label>

      {canEdit && (
        <div className="mod-actions">
          <button type="button" className="btn btn-primary" disabled={saveBlocked} onClick={save}>
            {state === "saving" ? s.saving : s.save}
          </button>
          {state === "saved" && (
            <span role="status" className="muted">
              {s.saved}
            </span>
          )}
        </div>
      )}

      {canEdit && <TryIt orbitId={orbitId} appId={appId} />}
    </div>
  );
}

/** Runs the saved settings on a sample, so nobody has to find out in production. */
function TryIt({ orbitId, appId }: { orbitId: string; appId: string }) {
  const { t } = useI18n();
  const s = useModerationText();
  const [point, setPoint] = useState<ModerationPoint>("input");
  const [text, setText] = useState("");
  const [busy, setBusy] = useState(false);
  const [verdict, setVerdict] = useState<ModerationVerdict | null>(null);
  const [error, setError] = useState<string | null>(null);

  const run = async () => {
    setBusy(true);
    setError(null);
    setVerdict(null);
    try {
      setVerdict(await moderationApi.test(orbitId, appId, point, text));
    } catch (e) {
      setError(errorText(t, e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="mod-test">
      <h3>{s.testTitle}</h3>
      <div className="field-pair">
        <label className="field">
          <span className="field-label">{s.testText}</span>
          <textarea rows={3} value={text} onChange={(e) => setText(e.target.value)} />
        </label>
        <label className="field">
          <span className="field-label">&nbsp;</span>
          <select value={point} onChange={(e) => setPoint(e.target.value as ModerationPoint)}>
            <option value="input">{s.testPoint.input}</option>
            <option value="output">{s.testPoint.output}</option>
          </select>
        </label>
      </div>
      <div className="mod-actions">
        <button type="button" className="btn btn-quiet" disabled={busy || !text.trim()} onClick={run}>
          {busy ? s.testing : s.testRun}
        </button>
      </div>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      {verdict && (
        <p className="mod-verdict" role="status" data-flagged={verdict.flagged}>
          <strong>{verdict.flagged ? s.flagged : s.passed}</strong>
          {verdict.reason ? ` · ${s.reason}: ${verdict.reason}` : ""}
          {verdict.error ? ` · ${s.checkerFailed}: ${verdict.error}` : ""}
        </p>
      )}
    </div>
  );
}
