// Every orbit gets its own small "orbit" picture: tilt, eccentricity and the
// planet's position come from the orbit ID, so the same orbit always looks the same.
function hash(s: string): number {
  let h = 2166136261;
  for (let i = 0; i < s.length; i++) {
    h ^= s.charCodeAt(i);
    h = Math.imul(h, 16777619);
  }
  return h >>> 0;
}

export function OrbitGlyph({ id, size = 40 }: { id: string; size?: number }) {
  const h = hash(id);
  const tilt = (h % 180) - 90;
  const ry = 6 + ((h >>> 8) % 9);
  const angle = ((h >>> 16) % 360) * (Math.PI / 180);
  const px = 20 + 15 * Math.cos(angle);
  const py = 20 + ry * Math.sin(angle);
  return (
    <svg width={size} height={size} viewBox="0 0 40 40" aria-hidden="true" className="orbit-glyph">
      <g transform={`rotate(${tilt} 20 20)`}>
        <ellipse cx="20" cy="20" rx="15" ry={ry} className="orbit-glyph-path" />
        <circle cx={px} cy={py} r="3.2" className="orbit-glyph-planet" />
      </g>
      <circle cx="20" cy="20" r="4.5" className="orbit-glyph-sun" />
    </svg>
  );
}
