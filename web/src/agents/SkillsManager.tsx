import { useEffect, useRef, useState, type FormEvent } from "react";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { agentsApi, type Skill, type SkillInput } from "./agentsApi";
import { useAgentText } from "./agentStrings";
import "./agents.css";

/**
 * The orbit's skills (SKILL.md): list, create, edit, upload a .md or .zip, delete.
 * With `attached` and `onToggle` each row gets a checkbox, which is how an agent
 * picks its skills; without them it is the plain skill store.
 */
export function SkillsManager(props: {
  orbitId: string;
  canEdit: boolean;
  attached?: string[];
  onToggle?: (id: string) => void;
  /** Called with the fresh list after every change, so a parent can drop deleted ids. */
  onLoaded?: (skills: Skill[]) => void;
  /** Skill id → number of agents using it, for the plain store. */
  usage?: Record<string, number>;
}) {
  const { orbitId, canEdit, attached, onToggle, onLoaded, usage } = props;
  const { t } = useI18n();
  const a = useAgentText();
  const [skills, setSkills] = useState<Skill[] | null>(null);
  const [editing, setEditing] = useState<Skill | "new" | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [note, setNote] = useState<string | null>(null);
  const file = useRef<HTMLInputElement>(null);

  const load = () =>
    agentsApi.skills(orbitId).then(
      (list) => {
        setSkills(list);
        onLoaded?.(list);
      },
      (e) => setError(errorText(t, e)),
    );
  useEffect(() => {
    void load();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [orbitId]);

  async function upload(f: File | undefined) {
    if (!f) return;
    setError(null);
    setNote(null);
    try {
      const r = await agentsApi.uploadSkill(orbitId, f);
      if (r.skipped.length) setNote(a.skillSkipped(r.skipped.length));
      await load();
      if (onToggle) onToggle(r.skill.id);
    } catch (e) {
      setError(errorText(t, e));
    } finally {
      if (file.current) file.current.value = "";
    }
  }

  async function remove(s: Skill) {
    if (!window.confirm(a.skillDeleteConfirm)) return;
    try {
      await agentsApi.deleteSkill(orbitId, s.id);
      if (attached?.includes(s.id)) onToggle?.(s.id);
      await load();
    } catch (e) {
      setError(errorText(t, e));
    }
  }

  return (
    <div className="skills-manager">
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      {note && <p className="field-hint">{note}</p>}
      {skills && skills.length === 0 && <p className="muted">{a.skillsNone}</p>}
      {skills && skills.length > 0 && (
        <ul className="knowledge-list">
          {skills.map((s) => (
            <li key={s.id}>
              <div className="knowledge-item skill-row" data-on={attached?.includes(s.id) || undefined}>
                {onToggle && (
                  <input
                    type="checkbox"
                    aria-label={s.name}
                    checked={attached?.includes(s.id) ?? false}
                    disabled={!canEdit}
                    onChange={() => onToggle(s.id)}
                  />
                )}
                <span className="assistant-row-text">
                  <span className="assistant-row-name skill-name">{s.name}</span>
                  <span className="muted skill-desc">{s.description}</span>
                  {usage && <span className="field-hint">{a.skillAttached(usage[s.id] ?? 0)}</span>}
                </span>
                {canEdit && (
                  <span className="skill-actions">
                    <button type="button" className="btn-text" onClick={() => setEditing(s)}>
                      {a.skillEdit}
                    </button>
                    <button type="button" className="btn-text danger-text" onClick={() => void remove(s)}>
                      {a.skillDelete}
                    </button>
                  </span>
                )}
              </div>
            </li>
          ))}
        </ul>
      )}
      {attached?.filter((id) => skills && !skills.some((s) => s.id === id)).map((id) => (
        <p key={id} className="field-hint">
          {a.skillMissing}
          <button type="button" className="btn-text" onClick={() => onToggle?.(id)}>
            ×
          </button>
        </p>
      ))}
      {canEdit && !editing && (
        <div className="skill-buttons">
          <button type="button" className="btn btn-quiet" onClick={() => setEditing("new")}>
            {a.skillAdd}
          </button>
          <button type="button" className="btn btn-quiet" onClick={() => file.current?.click()}>
            {a.skillUpload}
          </button>
          <input
            ref={file}
            type="file"
            accept=".md,.markdown,.zip"
            hidden
            onChange={(e) => void upload(e.target.files?.[0])}
          />
        </div>
      )}
      {editing && (
        <SkillEditor
          orbitId={orbitId}
          skill={editing === "new" ? null : editing}
          onCancel={() => setEditing(null)}
          onSaved={async (s) => {
            setEditing(null);
            await load();
            if (editing === "new" && onToggle) onToggle(s.id);
          }}
        />
      )}
    </div>
  );
}

function SkillEditor(props: { orbitId: string; skill: Skill | null; onCancel: () => void; onSaved: (s: Skill) => void }) {
  const { orbitId, skill, onCancel, onSaved } = props;
  const { t } = useI18n();
  const a = useAgentText();
  const [draft, setDraft] = useState<SkillInput>(
    skill ? { name: skill.name, description: skill.description, body: skill.body, files: skill.files } : { name: "", description: "", body: "", files: [] },
  );
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function submit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      const s = skill ? await agentsApi.updateSkill(orbitId, skill.id, draft) : await agentsApi.createSkill(orbitId, draft);
      onSaved(s);
    } catch (err) {
      setError(errorText(t, err));
      setBusy(false);
    }
  }
  const setFile = (i: number, patch: Partial<{ path: string; content: string }>) =>
    setDraft((d) => ({ ...d, files: d.files.map((f, k) => (k === i ? { ...f, ...patch } : f)) }));

  return (
    <form className="skill-editor" onSubmit={submit}>
      <label className="field">
        <span className="field-label">{a.skillName}</span>
        <input value={draft.name} maxLength={64} required onChange={(e) => setDraft({ ...draft, name: e.target.value })} />
        <span className="field-hint">{a.skillNameHint}</span>
      </label>
      <label className="field">
        <span className="field-label">{a.skillDescription}</span>
        <textarea value={draft.description} rows={2} maxLength={1024} required onChange={(e) => setDraft({ ...draft, description: e.target.value })} />
        <span className="field-hint">{a.skillDescriptionHint}</span>
      </label>
      <label className="field">
        <span className="field-label">{a.skillBody}</span>
        <textarea className="prompt-input" value={draft.body} rows={10} required onChange={(e) => setDraft({ ...draft, body: e.target.value })} />
      </label>
      <div className="field">
        <span className="field-label">{a.skillFiles}</span>
        <span className="field-hint">{a.skillFilesHint}</span>
        {draft.files.map((f, i) => (
          <div key={i} className="skill-file">
            <input
              value={f.path}
              placeholder={a.skillFilePath}
              aria-label={a.skillFilePath}
              onChange={(e) => setFile(i, { path: e.target.value })}
            />
            <textarea value={f.content} rows={4} aria-label={f.path} onChange={(e) => setFile(i, { content: e.target.value })} />
            <button type="button" className="btn-text danger-text" onClick={() => setDraft({ ...draft, files: draft.files.filter((_, k) => k !== i) })}>
              {a.skillRemoveFile}
            </button>
          </div>
        ))}
        <button type="button" className="btn-text" onClick={() => setDraft({ ...draft, files: [...draft.files, { path: "", content: "" }] })}>
          {a.skillAddFile}
        </button>
      </div>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      <div className="skill-buttons">
        <button className="btn btn-primary" type="submit" disabled={busy}>
          {a.skillSave}
        </button>
        <button className="btn btn-quiet" type="button" onClick={onCancel}>
          {a.cancel}
        </button>
      </div>
    </form>
  );
}

/** The orbit's skill store as a page of its own (a section next to Tools or Connections). */
export function SkillsPage({ orbit, usage }: { orbit: { id: string; role: string }; usage?: Record<string, number> }) {
  const a = useAgentText();
  return (
    <>
      <h2 className="app-page-title">{a.skillsPageTitle}</h2>
      <p className="lead section-lead">{a.skillsPageLead}</p>
      <SkillsManager orbitId={orbit.id} canEdit={orbit.role !== "viewer"} usage={usage} />
    </>
  );
}
