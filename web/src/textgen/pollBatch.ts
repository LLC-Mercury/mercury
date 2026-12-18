/** Wait for each response before scheduling another, and discard results after cleanup. */
export function pollBatch<T extends { status: string }>(
  read: () => Promise<T>,
  receive: (batch: T) => void,
  interval: number,
): () => void {
  let cancelled = false;
  let timer = setTimeout(tick, interval);

  async function tick() {
    const batch = await read().catch(() => null);
    if (cancelled) return;
    if (batch) {
      receive(batch);
      if (batch.status !== "running") return;
    }
    timer = setTimeout(tick, interval);
  }

  return () => {
    cancelled = true;
    clearTimeout(timer);
  };
}
