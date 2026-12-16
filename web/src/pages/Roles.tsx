import { useState, type FormEvent } from "react";
import { api, type AccessLevel, type Area, type CustomRole, type Orbit, type Role, type ScopedArea } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { useRolesText } from "./rolesStrings";
import "./roles.css";

export const AREAS: Area[] = ["assistants", "flows", "libraries", "tools", "launch", "spend", "members", "settings"];
const SCOPED: ScopedArea[] = ["assistants", "flows", "libraries"];
const LEVELS: AccessLevel[] = ["none", "view", "edit"];
type Base = CustomRole["base_role"];
type Item = { id: string; name: string };
type Draft = { name: string; base: Base; access: Record<Area, AccessLevel>; only: Partial<Record<ScopedArea, string[]>> };

const rankOf: Record<string, number> = { viewer: 1, editor: 2, admin: 3, owner: 4 };

function blank(): Draft {
  return { name: "", base: "viewer", access: Object.fromEntries(AREAS.map((a) => [a, "none"])) as Record<Area, AccessLevel>, only: {} };
}

/** Custom roles of an orbit: a list, and a form with the matrix of areas by access. */
export function Roles(props: {
  orbit: Orbit;
  roles: CustomRole[];
  items: Record<ScopedArea, Item[]>;
  onChanged: () => void;
}) {
  const { orbit, roles, items, onChanged } = props;
  const { t } = useI18n();
  const rt = useRolesText();
  const [editing, setEditing] = useState<{ id?: string; draft: Draft } | null>(null);
  const [error, setError] = useState<string | null>(null);
  // An admin can only make roles whose base is below admin.
  const bases: Base[] = (["admin", "editor", "viewer"] as Base[]).filter((b) => rankOf[b] < rankOf[orbit.role]);

  const guard = async (fn: () => Promise<unknown>) => {
    setError(null);
    try {
      await fn();
      onChanged();
      return true;
    } catch (e) {
      setError(errorText(t, e));
      return false;
    }
  };

  return (
    <section className="roles" aria-labelledby="roles-title">
      <h3 id="roles-title">{rt.title}</h3>
      <p className="muted">{rt.lead}</p>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      {roles.length === 0 && !editing && <p className="muted">{rt.none}</p>}
      <ul className="role-list">
        {roles.map((r) => (
          <li key={r.id}>
            <span className="role-name">
              {r.name}
              <span className="muted">
                {" "}
                {t.role[r.base_role]}, {rt.members(r.members)}
              </span>
            </span>
            <span className="member-actions">
              {rankOf[r.base_role] < rankOf[orbit.role] && (
                <>
                  <button
                    className="btn-text"
                    onClick={() =>
                      setEditing({
                        id: r.id,
                        draft: { name: r.name, base: r.base_role, access: { ...r.access }, only: { ...(r.only ?? {}) } },
                      })
                    }
                  >
                    {rt.edit}
                  </button>
                  <button
                    className="btn-text"
                    onClick={() => {
                      if (window.confirm(rt.confirmDelete.replace("{name}", r.name))) void guard(() => api.deleteRole(orbit.id, r.id));
                    }}
                  >
                    {rt.delete}
                  </button>
                </>
              )}
            </span>
          </li>
        ))}
      </ul>

      {editing ? (
        <RoleForm
          key={editing.id ?? "new"}
          draft={editing.draft}
          bases={bases}
          items={items}
          onCancel={() => setEditing(null)}
          onSave={async (d) => {
            const body = { name: d.name, base_role: d.base, access: d.access, only: d.only };
            const ok = await guard(() => (editing.id ? api.updateRole(orbit.id, editing.id, body) : api.createRole(orbit.id, body)));
            if (ok) setEditing(null);
          }}
        />
      ) : (
        bases.length > 0 && (
          <button className="btn btn-quiet" onClick={() => setEditing({ draft: { ...blank(), base: bases[bases.length - 1] } })}>
            {rt.newRole}
          </button>
        )
      )}
    </section>
  );
}

function RoleForm(props: {
  draft: Draft;
  bases: Base[];
  items: Record<ScopedArea, Item[]>;
  onCancel: () => void;
  onSave: (d: Draft) => Promise<void>;
}) {
  const { bases, items, onCancel, onSave } = props;
  const { t } = useI18n();
  const rt = useRolesText();
  const [d, setD] = useState<Draft>(props.draft);
  const [busy, setBusy] = useState(false);
  // The current base may be above what this admin can hand out (never saved in that case).
  const baseOptions = bases.includes(d.base) ? bases : [d.base, ...bases];

  const setBase = (base: Base) =>
    setD((x) => ({
      ...x,
      base,
      // A viewer cannot edit: demote whatever was set to edit.
      access: Object.fromEntries(AREAS.map((a) => [a, base === "viewer" && x.access[a] === "edit" ? "view" : x.access[a]])) as Record<Area, AccessLevel>,
    }));
  const toggle = (area: ScopedArea, id: string) =>
    setD((x) => {
      const cur = x.only[area] ?? [];
      const next = cur.includes(id) ? cur.filter((v) => v !== id) : [...cur, id];
      return { ...x, only: { ...x.only, [area]: next } };
    });

  async function submit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    await onSave(d);
    setBusy(false);
  }

  return (
    <form className="role-form" onSubmit={submit}>
      <div className="role-head">
        <label className="field" htmlFor="role-name">
          <span className="field-label">{rt.name}</span>
          <input id="role-name" value={d.name} maxLength={60} required onChange={(e) => setD({ ...d, name: e.target.value })} />
        </label>
        <label className="field" htmlFor="role-base">
          <span className="field-label">{rt.base}</span>
          <select id="role-base" value={d.base} onChange={(e) => setBase(e.target.value as Base)}>
            {baseOptions.map((b) => (
              <option key={b} value={b}>
                {t.role[b as Role]}
              </option>
            ))}
          </select>
        </label>
      </div>
      <p className="muted role-hint">{rt.baseHint}</p>

      <table className="role-matrix">
        <caption className="sr-only">{rt.access}</caption>
        <thead>
          <tr>
            <th scope="col">{rt.area}</th>
            {LEVELS.map((l) => (
              <th key={l} scope="col">
                {rt.levels[l]}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {AREAS.map((a) => (
            <tr key={a}>
              <th scope="row">{rt.areas[a]}</th>
              {LEVELS.map((l) => {
                const off = l === "edit" && d.base === "viewer";
                return (
                  <td key={l}>
                    <input
                      type="radio"
                      name={`area-${a}`}
                      aria-label={`${rt.areas[a]}: ${rt.levels[l]}`}
                      title={off ? rt.editNeedsBase : undefined}
                      checked={d.access[a] === l}
                      disabled={off}
                      onChange={() => setD({ ...d, access: { ...d.access, [a]: l } })}
                    />
                  </td>
                );
              })}
            </tr>
          ))}
        </tbody>
      </table>

      {SCOPED.filter((a) => d.access[a] !== "none").map((a) => (
        <fieldset key={a} className="role-only">
          <legend>
            {rt.areas[a].split(":")[0]}: {rt.only.toLowerCase()}
          </legend>
          {items[a].length === 0 ? (
            <p className="muted">{rt.onlyNone}</p>
          ) : (
            <ul>
              {items[a].map((it) => (
                <li key={it.id}>
                  <label>
                    <input type="checkbox" checked={(d.only[a] ?? []).includes(it.id)} onChange={() => toggle(a, it.id)} /> {it.name}
                  </label>
                </li>
              ))}
            </ul>
          )}
          <p className="muted role-hint">{(d.only[a] ?? []).length === 0 ? rt.onlyAll : rt.onlyHint}</p>
        </fieldset>
      ))}

      <div className="row-actions">
        <button className="btn btn-primary" type="submit" disabled={busy || d.name.trim() === ""}>
          {rt.save}
        </button>
        <button className="btn btn-quiet" type="button" onClick={onCancel}>
          {rt.cancel}
        </button>
      </div>
    </form>
  );
}
