import { api, type Orbit } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { launchApi } from "../launch/client";
import type { MenuItem } from "./Menu";
import { useShellText } from "./shellStrings";

/**
 * The "⋯" menu of an app, with what the API can do to the app itself: change its
 * name, export it to a file, delete it. (There is no call to copy an app, so no
 * duplicate row.) The page decides what happens around a delete.
 */
export function useAppMenu(args: {
  orbit: Orbit;
  appId: string;
  kind: "assistant" | "flow";
  /** Called before the app is deleted, so a pending save cannot bring it back. */
  beforeDelete?: () => void;
  onDeleted: () => void;
  onError: (message: string) => void;
}): MenuItem[] {
  const { orbit, appId, kind, beforeDelete, onDeleted, onError } = args;
  const { t } = useI18n();
  const st = useShellText();
  const canEdit = orbit.role !== "viewer";
  const items: MenuItem[] = [];
  if (canEdit)
    items.push({
      id: "rename",
      label: st.actRename,
      icon: "edit",
      onClick: () => {
        const input = document.querySelector<HTMLInputElement>(".studio-name");
        input?.focus();
        input?.select();
      },
    });
  items.push({
    id: "export",
    label: st.actExport,
    icon: "download",
    onClick: () => void launchApi.exportBlueprint(orbit.id, appId).catch((e) => onError(errorText(t, e))),
  });
  if (canEdit)
    items.push(
      { id: "sep", separator: true },
      {
        id: "delete",
        label: st.actDelete,
        icon: "trash",
        danger: true,
        onClick: async () => {
          if (!window.confirm(kind === "assistant" ? t.confirmDelete : st.confirmDeleteFlow)) return;
          beforeDelete?.();
          try {
            await (kind === "assistant" ? api.deleteAssistant(orbit.id, appId) : api.deleteFlow(orbit.id, appId));
            onDeleted();
          } catch (e) {
            onError(errorText(t, e));
          }
        },
      },
    );
  return items;
}
