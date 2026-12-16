import { useCallback, useEffect, useState } from "react";
import { api, type AccessLevel, type Area, type Orbit, type Permissions } from "../api";

const rank: Record<AccessLevel, number> = { none: 0, view: 1, edit: 2 };

/**
 * What the member may use in an orbit. A custom role only ever narrows the
 * base role, so a plain role (access null) allows everything its base does.
 * This only decides what the console shows: the server enforces the limits.
 */
export function useOrbitPermissions(orbitId: string | undefined) {
  const [perms, setPerms] = useState<Permissions | null>(null);
  const reload = useCallback(() => {
    if (!orbitId) return;
    api
      .permissions(orbitId)
      .then(setPerms)
      .catch(() => undefined);
  }, [orbitId]);
  useEffect(() => {
    setPerms(null);
    reload();
  }, [reload]);

  const level = (area: Area): AccessLevel => (perms?.access ? perms.access[area] : "edit");
  const can = (area: Area, need: AccessLevel = "view") => rank[level(area)] >= rank[need];
  /**
   * The orbit as the panels of one area should see it: with view access only,
   * the member looks like a viewer, which hides the create and edit controls.
   */
  const orbitFor = (orbit: Orbit, area: Area): Orbit =>
    perms?.access && level(area) !== "edit" && orbit.role !== "owner" ? { ...orbit, role: "viewer" } : orbit;
  return { perms, can, orbitFor, reload };
}

export type OrbitPermissions = ReturnType<typeof useOrbitPermissions>;
