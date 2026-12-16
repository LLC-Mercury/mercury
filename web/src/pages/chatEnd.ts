/** The token counts of a finished turn. A public page's last event carries no
 * usage (what the orbit pays stays with the orbit), so the counts may be absent. */
export function endTokens(r: { usage?: { input_tokens: number; output_tokens: number } | null }): { tokens_in: number; tokens_out: number } {
  return { tokens_in: r.usage?.input_tokens ?? 0, tokens_out: r.usage?.output_tokens ?? 0 };
}
