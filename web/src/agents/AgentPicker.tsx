import { useEffect, useState } from "react";
import { agentsApi, type AgentApp } from "./agentsApi";
import { useAgentText } from "./agentStrings";

/** Chooses a saved agent of the orbit (the agent_app flow node). */
export function AgentPicker(props: { orbitId: string; value: string; onChange: (id: string) => void; invalid?: boolean }) {
  const { orbitId, value, onChange, invalid } = props;
  const a = useAgentText();
  const [agents, setAgents] = useState<AgentApp[] | null>(null);
  useEffect(() => {
    agentsApi.list(orbitId).then(setAgents, () => setAgents([]));
  }, [orbitId]);
  const known = agents?.some((x) => x.id === value) ?? true;
  return (
    <label className="field">
      <span className="field-label">{a.nodeAgentPick}</span>
      <select value={value} aria-invalid={invalid || undefined} onChange={(e) => onChange(e.target.value)}>
        <option value="">{agents && agents.length === 0 ? a.nodeAgentNone : "—"}</option>
        {!known && <option value={value}>{value}</option>}
        {agents?.map((x) => (
          <option key={x.id} value={x.id}>
            {(x.config.profile?.icon ? x.config.profile.icon + " " : "") + x.name}
          </option>
        ))}
      </select>
      <span className="field-hint">{a.nodeAgentHint}</span>
    </label>
  );
}
