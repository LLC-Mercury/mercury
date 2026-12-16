// The "Get started" checklist: its tasks, where each one is done, and what the card shows.
// Pure, so it is tested without a browser.

export type TaskId = "provider" | "app" | "knowledge" | "publish";
export type ChecklistState = "" | "collapsed" | "dismissed";

export type Checklist = {
  tasks: { id: TaskId; done: boolean }[];
  done: number;
  total: number;
  state: ChecklistState;
  /** The server's verdict: false when everything is done or the user dismissed the card. */
  visible: boolean;
};

/** Where a task is done, inside the orbit. */
export function taskPath(orbitId: string, id: TaskId): string {
  const base = `/o/${encodeURIComponent(orbitId)}`;
  switch (id) {
    case "provider":
      return `${base}/integrations/providers`;
    case "app":
      return `${base}/studio`;
    case "knowledge":
      return `${base}/knowledge`;
    case "publish":
      return `${base}/studio`;
  }
}

/** The task to do next: the first one not done. */
export function nextTask(c: Pick<Checklist, "tasks">): TaskId | null {
  return c.tasks.find((t) => !t.done)?.id ?? null;
}

/** Share of the work done, 0..100, for the thin progress bar. */
export function percent(c: Pick<Checklist, "done" | "total">): number {
  return c.total <= 0 ? 0 : Math.min(100, Math.round((c.done / c.total) * 100));
}

/** Whether the card is on screen at all (the server decides; a stale answer with everything done is hidden too). */
export function showCard(c: Checklist | null): boolean {
  return !!c && c.visible && c.done < c.total && c.state !== "dismissed";
}
