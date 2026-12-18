export function MercuryMark({ size, decorative = false }: { size: number; decorative?: boolean }) {
  return (
    <svg
      className="mercury-mark"
      width={size}
      height={size}
      viewBox="0 0 30 30"
      aria-hidden={decorative || undefined}
      role={decorative ? undefined : "img"}
      aria-label={decorative ? undefined : "Mercury"}
    >
      <rect width="30" height="30" rx="9" fill="var(--mercury-mark)" />
      <g className="mercury-mark-rings" fill="none" stroke="var(--mercury-mark-ink)">
        <ellipse cx="15" cy="15" rx="10" ry="4" transform="rotate(-42 15 15)" />
        <ellipse cx="15" cy="15" rx="10" ry="4" transform="rotate(42 15 15)" />
      </g>
      <circle cx="15" cy="15" r="2" fill="var(--mercury-mark-ink)" />
    </svg>
  );
}
