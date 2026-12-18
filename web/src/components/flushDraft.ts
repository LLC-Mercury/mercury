/** Save pending edits in order. A caller can publish or run the draft after this resolves. */
export async function flushDraft<D>(
  draft: { current: D | null },
  dirty: { current: boolean },
  inflight: { current: Promise<void> | null },
  save: (value: D) => Promise<void>,
): Promise<void> {
  for (;;) {
    if (inflight.current) {
      await inflight.current;
      continue;
    }
    const value = draft.current;
    if (!dirty.current || value === null) return;
    dirty.current = false;
    inflight.current = save(value)
      .catch((error: unknown) => {
        dirty.current = true;
        throw error;
      })
      .finally(() => { inflight.current = null; });
  }
}
