// Pure helpers of the log archive page; no React, no imports of the app, so they are tested alone.

/** How long logs stay in the live database; 0 is forever (nothing is archived). */
export const LIVE_CHOICES = [0, 30, 90, 180, 365] as const;
/** After how many days archive files are deleted; 0 is never. */
export const ARCHIVE_CHOICES = [0, 365, 730, 1095, 1825] as const;

export type Settings = { live_days: number; archive_days: number };

export type LastRun = {
  at: string | null;
  status: "" | "ok" | "error";
  error?: string;
  archives: number;
  records: number;
};

export type ArchiveFile = {
  id: string;
  day: string;
  part: number;
  size: number;
  sha256: string;
  conversations: number;
  messages: number;
  flow_runs: number;
  node_runs: number;
  tokens_in: number;
  tokens_out: number;
  cost_micros: number;
  state: "pending" | "complete";
  created_at: string;
};

/** Records in a file: messages and flow runs (conversations and node runs are context). */
export function recordCount(f: Pick<ArchiveFile, "messages" | "flow_runs">): number {
  return f.messages + f.flow_runs;
}

/** 1536 -> "1.5 KB". */
export function fileSize(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`;
  const units = ["KB", "MB", "GB", "TB"];
  let v = bytes / 1024;
  let i = 0;
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024;
    i++;
  }
  return `${v >= 10 ? Math.round(v) : Math.round(v * 10) / 10} ${units[i]}`;
}

/** The first characters of a checksum, for a table cell. */
export function shortHash(sha: string): string {
  return sha.length > 12 ? sha.slice(0, 12) : sha;
}

/** The name the browser saves a download under. */
export function archiveFileName(f: Pick<ArchiveFile, "day" | "part">): string {
  return f.part > 1 ? `mercury-logs-${f.day}-part${f.part}.jsonl.gz` : `mercury-logs-${f.day}.jsonl.gz`;
}

/** Whether the form differs from what the server has. */
export function settingsChanged(a: Settings, b: Settings): boolean {
  return a.live_days !== b.live_days || a.archive_days !== b.archive_days;
}

/** The archives to show: newest day first, and a day's later parts before its first. */
export function sortFiles(files: ArchiveFile[]): ArchiveFile[] {
  return [...files].sort((a, b) => (a.day === b.day ? b.part - a.part : a.day < b.day ? 1 : -1));
}

/** The note under the retention choice; a real change needs a warning, "forever" does not. */
export function needsWarning(live: number): boolean {
  return live > 0;
}
