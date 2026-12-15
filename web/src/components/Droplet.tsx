import { m, useReducedMotion } from "motion/react";
import { useId } from "react";

// Three outlines with the same command structure, so Motion can morph between them.
const shapes = [
  "M200 40 C 245 110, 320 170, 320 245 C 320 315, 266 365, 200 365 C 134 365, 80 315, 80 245 C 80 170, 155 110, 200 40 Z",
  "M206 54 C 252 120, 326 178, 322 252 C 318 318, 262 362, 198 362 C 132 362, 78 318, 82 248 C 86 178, 160 120, 206 54 Z",
  "M195 48 C 240 114, 316 168, 318 244 C 320 312, 270 368, 202 366 C 136 364, 82 312, 82 244 C 82 170, 150 116, 195 48 Z",
];

/** The Mercury mark: a quicksilver drop that lands once, then slowly breathes. */
export function Droplet({ size = 360 }: { size?: number }) {
  const reduce = useReducedMotion();
  const uid = useId().replace(/:/g, "");
  const body = `body-${uid}`;
  const clip = `clip-${uid}`;
  const band = `band-${uid}`;

  const morph = reduce
    ? {}
    : {
        animate: { d: [shapes[0], shapes[1], shapes[2], shapes[0]] },
        transition: { duration: 9, ease: "easeInOut" as const, repeat: Infinity, delay: 1.2 },
      };

  return (
    <m.svg
      viewBox="0 0 400 420"
      width={size}
      height={(size * 420) / 400}
      role="img"
      aria-label="Mercury"
      className="droplet"
      initial={reduce ? false : { y: -140, scaleX: 0.82, scaleY: 1.18, opacity: 0 }}
      animate={{ y: 0, scaleX: 1, scaleY: 1, opacity: 1 }}
      transition={{ type: "spring", stiffness: 140, damping: 9, mass: 1.1, opacity: { duration: 0.25 } }}
      style={{ transformOrigin: "50% 90%" }}
    >
      <defs>
        <radialGradient id={body} cx="36%" cy="34%" r="72%">
          <stop offset="0" stopColor="var(--qs-hi)" />
          <stop offset="0.32" stopColor="var(--qs-1)" />
          <stop offset="0.7" stopColor="var(--qs-2)" />
          <stop offset="1" stopColor="var(--qs-3)" />
        </radialGradient>
        <linearGradient id={band} x1="0" y1="0" x2="0" y2="1">
          <stop offset="0" stopColor="var(--qs-hi)" stopOpacity="0" />
          <stop offset="0.5" stopColor="var(--qs-hi)" stopOpacity="0.55" />
          <stop offset="1" stopColor="var(--qs-hi)" stopOpacity="0" />
        </linearGradient>
        <clipPath id={clip}>
          <m.path d={shapes[0]} {...morph} />
        </clipPath>
      </defs>

      <ellipse cx="200" cy="392" rx="118" ry="14" className="droplet-shadow" />
      <m.path d={shapes[0]} fill={`url(#${body})`} {...morph} />
      <g clipPath={`url(#${clip})`}>
        {/* The horizon reflected in the metal. */}
        <rect x="40" y="250" width="320" height="46" fill={`url(#${band})`} />
        {/* The sun, caught on the rim. */}
        <ellipse cx="318" cy="210" rx="30" ry="70" className="droplet-sun" />
        <ellipse cx="148" cy="150" rx="34" ry="52" transform="rotate(-24 148 150)" className="droplet-gloss" />
      </g>
    </m.svg>
  );
}
