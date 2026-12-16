import { ApiError, currentToken, readResponse, refresh, request } from "../api";
import type { ArchiveFile, LastRun, Settings } from "./archiveModel";

export type ArchiveState = { settings: Settings; last_run: LastRun; live_choices: number[] };

const o = (orbitId: string) => `/api/v1/orbits/${orbitId}/log-archive`;

export const archiveApi = {
  get: (orbitId: string) => request<ArchiveState>("GET", o(orbitId)),
  save: (orbitId: string, s: Settings) => request<ArchiveState>("PUT", o(orbitId), s),
  files: (orbitId: string) => request<{ data: ArchiveFile[] }>("GET", `${o(orbitId)}/files`),
  remove: (orbitId: string, id: string) => request<void>("DELETE", `${o(orbitId)}/files/${id}`),
  /**
   * Downloads one archive as a file. The request carries the access token, so it
   * cannot be a plain link; the browser gets the bytes as a blob and saves them.
   */
  download: async (orbitId: string, id: string, fileName: string): Promise<void> => {
    const url = `${o(orbitId)}/files/${id}/download`;
    const send = () => fetch(url, { headers: { Authorization: `Bearer ${currentToken() ?? ""}` }, credentials: "same-origin" });
    let res = await send();
    if (res.status === 401 && currentToken() !== null && (await refresh())) res = await send();
    if (!res.ok) {
      await readResponse<never>(res); // throws the ApiError the server sent
      throw new ApiError(res.status, "unknown", "download failed");
    }
    const blob = await res.blob();
    const href = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = href;
    a.download = fileName;
    document.body.appendChild(a);
    a.click();
    a.remove();
    setTimeout(() => URL.revokeObjectURL(href), 10_000);
  },
};
