import { useEffect, useRef, useState } from "react";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { agentsApi, type AgentFile } from "./agentsApi";
import { useAgentText } from "./agentStrings";

const accept = ".txt,.md,.markdown,.csv,.tsv,.html,.htm,.json,.yaml,.yml,.xml,.log,.pdf,.docx,.pptx,.xlsx";

function size(n: number): string {
  return n >= 1 << 20 ? `${(n / (1 << 20)).toFixed(1)} MB` : `${Math.max(1, Math.round(n / 1024))} KB`;
}

/** Small files kept in the agent's context. They are saved on the server at once, not with the draft. */
export function AgentFiles(props: { orbitId: string; agentId: string; canEdit: boolean }) {
  const { orbitId, agentId, canEdit } = props;
  const { t } = useI18n();
  const a = useAgentText();
  const [files, setFiles] = useState<AgentFile[] | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const input = useRef<HTMLInputElement>(null);

  const load = () => agentsApi.files(orbitId, agentId).then(setFiles, (e) => setError(errorText(t, e)));
  useEffect(() => {
    void load();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [orbitId, agentId]);

  async function add(f: File | undefined) {
    if (!f) return;
    setBusy(true);
    setError(null);
    try {
      await agentsApi.uploadFile(orbitId, agentId, f);
      await load();
    } catch (e) {
      setError(errorText(t, e));
    } finally {
      setBusy(false);
      if (input.current) input.current.value = "";
    }
  }

  return (
    <div className="agent-files">
      <span className="field-hint">{a.filesHint}</span>
      {files && files.length === 0 && <p className="muted">{a.filesNone}</p>}
      {files && files.length > 0 && (
        <ul className="knowledge-list">
          {files.map((f) => (
            <li key={f.id}>
              <div className="knowledge-item skill-row">
                <span className="assistant-row-text">
                  <span className="assistant-row-name">{f.name}</span>
                  <span className="muted">
                    {size(f.size)} · {a.fileChars(f.chars)}
                  </span>
                </span>
                {canEdit && (
                  <button
                    type="button"
                    className="btn-text danger-text"
                    onClick={() =>
                      agentsApi.deleteFile(orbitId, agentId, f.id).then(load, (e) => setError(errorText(t, e)))
                    }
                  >
                    {a.fileRemove}
                  </button>
                )}
              </div>
            </li>
          ))}
        </ul>
      )}
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      {canEdit && (
        <div className="skill-buttons">
          <button type="button" className="btn btn-quiet" disabled={busy} onClick={() => input.current?.click()}>
            {busy ? a.fileUploading : a.fileAdd}
          </button>
          <input ref={input} type="file" accept={accept} hidden onChange={(e) => void add(e.target.files?.[0])} />
        </div>
      )}
    </div>
  );
}
