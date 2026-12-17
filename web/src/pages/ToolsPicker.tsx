import { useEffect, useState } from "react";
import { api, type AgentConfig, type Connector } from "../api";
import { useI18n } from "../i18n";
import { KindBadge } from "./Connectors";

/** Chooses the connections whose tools an assistant may call. */
export function ToolsPicker(props: {
  orbitId: string;
  value: AgentConfig | undefined;
  onChange: (a: AgentConfig) => void;
  /** Hides the max-steps field when the page shows it elsewhere (the Agents section). */
  hideSteps?: boolean;
  /** The page already has a heading with the same name (a collapsible section); the legend stays for screen readers. */
  hideLegend?: boolean;
}) {
  const { orbitId, onChange } = props;
  const value: AgentConfig = { ...props.value, tools: props.value?.tools ?? [] };
  const { t } = useI18n();
  const [connectors, setConnectors] = useState<Connector[] | null>(null);

  useEffect(() => {
    api
      .connectors(orbitId)
      .then(setConnectors)
      .catch(() => setConnectors([]));
  }, [orbitId]);

  const on = (id: string) => value.tools.some((r) => r.connector === id);
  const toggle = (id: string) =>
    onChange({
      ...value,
      tools: on(id) ? value.tools.filter((r) => r.connector !== id) : [...value.tools, { connector: id }],
    });
  const stored = connectors?.filter((c) => c.kind !== "builtin") ?? [];

  return (
    <fieldset className="knowledge-block tools-block">
      <legend className={props.hideLegend ? "sr-only" : "field-label"}>{t.tools.picker}</legend>
      <span className="field-hint">{t.tools.pickerHint}</span>
      {connectors && (
        <ul className="knowledge-list">
          {connectors.map((c) => {
            const checked = on(c.id);
            const usable = c.tools.filter((x) => !x.off);
            return (
              <li key={c.id}>
                <label className="knowledge-item" data-on={checked || undefined}>
                  <input type="checkbox" checked={checked} onChange={() => toggle(c.id)} />
                  <KindBadge kind={c.kind} />
                  <span className="assistant-row-text">
                    <span className="assistant-row-name">{c.kind === "builtin" ? t.tools.builtinName : c.name}</span>
                    <span className="muted">
                      {usable.map((x) => x.title || x.name).join(", ") || t.tools.count(0)}
                    </span>
                  </span>
                </label>
              </li>
            );
          })}
        </ul>
      )}
      {connectors && stored.length === 0 && <span className="field-hint">{t.tools.pickerNone}</span>}
      {value.tools.length > 0 && !props.hideSteps && (
        <label className="field steps-field">
          <span className="field-label">{t.tools.maxSteps}</span>
          <input
            type="number"
            min={1}
            max={20}
            value={value.max_steps || 6}
            onChange={(e) => onChange({ ...value, max_steps: Math.max(1, Math.min(20, Number(e.target.value) || 6)) })}
          />
          <span className="field-hint">{t.tools.maxStepsHint}</span>
        </label>
      )}
    </fieldset>
  );
}
