import { useEffect, useState } from "react";
import { useI18n } from "../i18n";
import { agentsApi, type StrategyInfo } from "./agentsApi";
import { useAgentText } from "./agentStrings";
import "./agents.css";

/** Read-only list of the agent strategies (a page of the Integrations section). */
export function AgentStrategies() {
  const { lang } = useI18n();
  const a = useAgentText();
  const [list, setList] = useState<StrategyInfo[] | null>(null);
  useEffect(() => {
    agentsApi.strategies().then(setList, () => setList([]));
  }, []);
  return (
    <>
      <h2 className="app-page-title">{a.stratTitle}</h2>
      <p className="lead section-lead">{a.stratLead}</p>
      {list && list.length === 0 && <p className="muted">{a.stratEmpty}</p>}
      <ul className="strategy-cards">
        {list?.map((s) => (
          <li key={s.id} className="strategy-card">
            <div className="strategy-head">
              <strong>{s.name[lang]}</strong>
              <code className="strategy-id">{s.id}</code>
            </div>
            <p>{s.description[lang]}</p>
            <div className="strategy-tags">
              <span className="strategy-tag">{s.native_tools ? a.stratNative : a.stratText}</span>
              {s.builtin && <span className="strategy-tag">{a.stratBuiltin}</span>}
            </div>
          </li>
        ))}
      </ul>
    </>
  );
}
