/** How a run or answer status is shown in a log row: a plain tone, so the CSS needs no list of statuses. */
export type StatusTone = "ok" | "bad" | "wait";

export function statusTone(status: string): StatusTone {
  switch (status) {
    case "done":
    case "succeeded":
      return "ok";
    case "failed":
    case "error":
    case "stopped":
      return "bad";
    default:
      return "wait";
  }
}

/** Whether the log is of a form flow (runs with inputs), not of a chat: wording and filters differ. */
export function isRunLog(kind: string | undefined): boolean {
  return kind === "flow";
}

/** A status that always has a word: the label from the table, else the raw value. */
export function statusLabel(table: Record<string, string>, status: string): string {
  return table[status] ?? (status === "done" ? table.succeeded : undefined) ?? status;
}
