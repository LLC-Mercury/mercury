import { useEffect, useState, type ReactNode } from "react";
import { api, type Knowledge, type Library } from "../api";
import { useI18n } from "../i18n";
import { LibraryMark, librarySummary } from "./Libraries";
import { MetadataFilterEditor, useMetadataKeys } from "./MetadataFilter";

/** Chooses the knowledge bases an assistant answers from. */
export function KnowledgePicker(props: {
  orbitId: string;
  value: Knowledge | undefined;
  onChange: (k: Knowledge) => void;
  /** Draws a filter value field whose text may hold {{references}} (a flow step). */
  filterValueInput?: (value: string, onChange: (v: string) => void, label: string) => ReactNode;
  filterHint?: string;
  /** Set in a flow step: replaces the assistant hint and hides the assistant-only switches. */
  stepHint?: string;
}) {
  const { orbitId, onChange, filterValueInput, filterHint, stepHint } = props;
  // Older configs and empty Go slices arrive without a list.
  const value: Knowledge = { ...props.value, libraries: props.value?.libraries ?? [] };
  const { t } = useI18n();
  const metaKeys = useMetadataKeys(orbitId, value.libraries);
  const [libraries, setLibraries] = useState<Library[] | null>(null);

  useEffect(() => {
    api
      .libraries(orbitId)
      .then(setLibraries)
      .catch(() => setLibraries([]));
  }, [orbitId]);

  const toggle = (id: string) =>
    onChange({
      ...value,
      libraries: value.libraries.includes(id)
        ? value.libraries.filter((x) => x !== id)
        : [...value.libraries, id],
    });

  return (
    <fieldset className="knowledge-block">
      <legend className="field-label">{t.lib.knowledge}</legend>
      <span className="field-hint">{stepHint ?? t.lib.knowledgeHint}</span>
      {libraries && libraries.length === 0 && (
        <span className="field-hint">{t.lib.noLibraries}</span>
      )}
      {libraries && libraries.length > 0 && (
        <ul className="knowledge-list">
          {libraries.map((l) => {
            const on = value.libraries.includes(l.id);
            return (
              <li key={l.id}>
                <label className="knowledge-item" data-on={on || undefined}>
                  <input type="checkbox" checked={on} onChange={() => toggle(l.id)} />
                  <LibraryMark busy={l.pending > 0} />
                  <span className="assistant-row-text">
                    <span className="assistant-row-name">{l.name}</span>
                    <span className="muted">{librarySummary(t, l)}</span>
                  </span>
                </label>
              </li>
            );
          })}
        </ul>
      )}
      {value.libraries.length > 0 && (
        <MetadataFilterEditor
          value={value.filter}
          onChange={(filter) => onChange({ ...value, filter })}
          keys={metaKeys}
          templated={Boolean(filterValueInput)}
          valueInput={filterValueInput}
          hint={filterHint}
        />
      )}
      {value.libraries.length > 0 && !stepHint && (
        <label className="check">
          <input
            type="checkbox"
            checked={Boolean(value.strict)}
            onChange={(e) => onChange({ ...value, strict: e.target.checked })}
          />
          <span>
            {t.lib.strict}
            <span className="field-hint check-hint">{t.lib.strictHint}</span>
          </span>
        </label>
      )}
      {value.libraries.length > 0 && !stepHint && (
        <label className="check">
          <input
            type="checkbox"
            checked={Boolean(value.as_tool)}
            onChange={(e) => onChange({ ...value, as_tool: e.target.checked })}
          />
          <span>
            {t.tools.asTool}
            <span className="field-hint check-hint">{t.tools.asToolHint}</span>
          </span>
        </label>
      )}
    </fieldset>
  );
}
