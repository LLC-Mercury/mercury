import { useEffect, useRef, useState, type FormEvent } from "react";
import { api, type Connector, type Library } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { applyProposal, proposalChanges, type Change, type Draft, type Names, type ProposalKey } from "./agentDraft";
import { agentsApi, type BuildMessage, type Proposal, type Skill } from "./agentsApi";
import { useAgentText, type AgentText } from "./agentStrings";

type Turn = { role: "user" | "assistant"; content: string; proposal?: Proposal; state?: "open" | "applied" | "dismissed" };

/**
 * Build mode: the person describes the agent, the orbit's model proposes its
 * setup, and the proposal comes back as a diff to apply, field by field.
 * Nothing changes until "Apply".
 */
export function AgentBuild(props: {
  orbitId: string;
  agentId: string;
  draft: Draft;
  ready: boolean;
  canEdit: boolean;
  /** Saves the draft first, so the server asks the model chosen on the left. */
  beforeSend: () => Promise<void>;
  onApply: (next: Draft) => void;
}) {
  const { orbitId, agentId, draft, ready, canEdit, beforeSend, onApply } = props;
  const { t } = useI18n();
  const a = useAgentText();
  const [turns, setTurns] = useState<Turn[]>([]);
  const [text, setText] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [connectors, setConnectors] = useState<Connector[]>([]);
  const [libraries, setLibraries] = useState<Library[]>([]);
  const [skills, setSkills] = useState<Skill[]>([]);
  const end = useRef<HTMLDivElement>(null);

  useEffect(() => {
    api.connectors(orbitId).then(setConnectors, () => {});
    api.libraries(orbitId).then(setLibraries, () => {});
    agentsApi.skills(orbitId).then(setSkills, () => {});
  }, [orbitId]);
  useEffect(() => end.current?.scrollIntoView?.({ block: "nearest" }), [turns, busy]);

  const names: Names = {
    skills: Object.fromEntries(skills.map((s) => [s.id, s.name])),
    connectors: Object.fromEntries(connectors.map((c) => [c.id, c.kind === "builtin" ? "Mercury" : c.name])),
    libraries: Object.fromEntries(libraries.map((l) => [l.id, l.name])),
  };

  async function send(e?: FormEvent) {
    e?.preventDefault();
    const q = text.trim();
    if (!q || busy || !ready) return;
    setText("");
    setError(null);
    const next: Turn[] = [...turns, { role: "user", content: q }];
    setTurns(next);
    setBusy(true);
    try {
      await beforeSend();
      const messages: BuildMessage[] = next.map(({ role, content }) => ({ role, content }));
      const r = await agentsApi.build(orbitId, agentId, {
        messages,
        connectors: connectors.map((c) => ({
          id: c.id,
          name: c.kind === "builtin" ? "Mercury built-in tools" : c.name,
          tools: c.tools.filter((x) => !x.off).map((x) => x.name),
        })),
        libraries: libraries.map((l) => ({ id: l.id, name: l.name })),
      });
      setTurns([...next, { role: "assistant", content: r.reply, proposal: r.proposal, state: r.proposal ? "open" : undefined }]);
    } catch (err) {
      setError(errorText(t, err));
    } finally {
      setBusy(false);
    }
  }

  const apply = (i: number, keys: Set<ProposalKey>) => {
    const p = turns[i].proposal;
    if (!p) return;
    onApply(applyProposal(draft, p, keys));
    setTurns(turns.map((x, k) => (k === i ? { ...x, state: "applied" } : x)));
  };

  return (
    <div className="agent-build">
      <div className="agent-build-log" aria-live="polite">
        {turns.length === 0 && <p className="muted agent-build-intro">{a.buildIntro}</p>}
        {!ready && <p className="form-error">{a.buildNoModel}</p>}
        {turns.map((x, i) => (
          <div key={i} className={`build-turn is-${x.role}`}>
            <span className="build-who">{x.role === "user" ? a.buildYou : a.buildModel}</span>
            <p className="build-text">{x.content}</p>
            {x.proposal && (
              <ProposalDiff
                draft={draft}
                proposal={x.proposal}
                names={names}
                state={x.state ?? "open"}
                canEdit={canEdit}
                a={a}
                onApply={(keys) => apply(i, keys)}
                onDismiss={() => setTurns(turns.map((y, k) => (k === i ? { ...y, state: "dismissed" } : y)))}
              />
            )}
          </div>
        ))}
        {busy && <p className="muted">{a.buildThinking}</p>}
        {error && (
          <p className="form-error" role="alert">
            {error}
          </p>
        )}
        <div ref={end} />
      </div>
      <form className="agent-build-form" onSubmit={send}>
        <textarea
          value={text}
          rows={3}
          maxLength={4000}
          placeholder={a.buildPlaceholder}
          aria-label={a.buildPlaceholder}
          disabled={!canEdit}
          onChange={(e) => setText(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === "Enter" && !e.shiftKey && !e.nativeEvent.isComposing) void send(e);
          }}
        />
        <div className="agent-build-actions">
          {turns.length > 0 && (
            <button type="button" className="btn-text" onClick={() => setTurns([])}>
              {a.buildReset}
            </button>
          )}
          <button className="btn btn-primary" type="submit" disabled={!canEdit || busy || !ready || !text.trim()}>
            {a.buildSend}
          </button>
        </div>
      </form>
    </div>
  );
}

const labels = (a: AgentText): Record<ProposalKey, string> => ({
  name: a.fieldName,
  role: a.fieldRole,
  description: a.fieldDescription,
  icon: a.fieldIcon,
  prompt: a.fieldPrompt,
  greeting: a.fieldGreeting,
  strategy: a.fieldStrategy,
  max_steps: a.fieldMaxSteps,
  skills: a.fieldSkills,
  connectors: a.fieldConnectors,
  libraries: a.fieldLibraries,
});

function ProposalDiff(props: {
  draft: Draft;
  proposal: Proposal;
  names: Names;
  state: "open" | "applied" | "dismissed";
  canEdit: boolean;
  a: AgentText;
  onApply: (keys: Set<ProposalKey>) => void;
  onDismiss: () => void;
}) {
  const { draft, proposal, names, state, canEdit, a, onApply, onDismiss } = props;
  // Computed against the draft as it was when the proposal came; recomputed
  // while open so a manual edit in between does not show a stale "before".
  const changes: Change[] = proposalChanges(draft, proposal, names);
  const [off, setOff] = useState<Set<ProposalKey>>(new Set());
  const label = labels(a);
  if (state === "dismissed") return null;
  if (state === "applied") return <p className="build-applied">{a.buildApplied}</p>;
  if (changes.length === 0) return <p className="muted">{a.buildNothing}</p>;
  const chosen = new Set(changes.map((c) => c.key).filter((k) => !off.has(k)));
  return (
    <div className="build-diff">
      <strong className="build-diff-title">{a.buildProposal}</strong>
      {changes.map((c) => (
        <label key={c.key} className="build-change">
          <input
            type="checkbox"
            checked={!off.has(c.key)}
            disabled={!canEdit}
            onChange={() => {
              const n = new Set(off);
              if (n.has(c.key)) n.delete(c.key);
              else n.add(c.key);
              setOff(n);
            }}
          />
          <span className="build-change-body">
            <span className="field-label">{label[c.key]}</span>
            {c.added || c.removed ? (
              <span className="build-list">
                {c.added?.map((x) => (
                  <span key={"+" + x} className="diff-add">
                    + {x}
                  </span>
                ))}
                {c.removed?.map((x) => (
                  <span key={"-" + x} className="diff-del">
                    − {x}
                  </span>
                ))}
              </span>
            ) : (
              <span className="build-sides">
                <span className="diff-del" title={a.was}>
                  {c.before || `(${a.empty_})`}
                </span>
                <span className="diff-add" title={a.becomes}>
                  {c.after}
                </span>
              </span>
            )}
          </span>
        </label>
      ))}
      <div className="build-diff-actions">
        <button className="btn btn-primary" disabled={!canEdit || chosen.size === 0} onClick={() => onApply(chosen)}>
          {a.buildApply}
        </button>
        <button className="btn btn-quiet" onClick={onDismiss}>
          {a.buildDismiss}
        </button>
      </div>
    </div>
  );
}
