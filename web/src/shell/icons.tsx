import type { ReactNode } from "react";

// Simple line icons, one stroke weight, drawn on a 20px grid. No icon library on purpose.
const paths: Record<string, ReactNode> = {
  assistants: <path d="M4 5.5A1.5 1.5 0 0 1 5.5 4h9A1.5 1.5 0 0 1 16 5.5v6a1.5 1.5 0 0 1-1.5 1.5H9.5L6 16v-3h-.5A1.5 1.5 0 0 1 4 11.5z" />,
  flows: (
    <>
      <circle cx="5" cy="5" r="2" />
      <circle cx="15" cy="10" r="2" />
      <circle cx="5" cy="15" r="2" />
      <path d="M7 5h2a4 4 0 0 1 4 4M7 15h2a4 4 0 0 0 4-4" />
    </>
  ),
  libraries: <path d="M4 16.5v-12A1.5 1.5 0 0 1 5.5 3H16v12H5.5A1.5 1.5 0 0 0 4 16.5zm0 0A1.5 1.5 0 0 0 5.5 18H16v-3" />,
  tools: <path d="M12.5 3.5a3.5 3.5 0 0 0-3.2 4.9l-5.4 5.4a1.6 1.6 0 0 0 2.3 2.3l5.4-5.4a3.5 3.5 0 0 0 4.9-3.2l-2.2 2.2-2-.5-.5-2z" />,
  insights: <path d="M3.5 16.5h13M5 13l3.5-4 3 2.5L16 6" />,
  spend: (
    <>
      <circle cx="10" cy="10" r="7" />
      <path d="M10 6v8M12 8.3c-.4-.6-1.1-.9-2-.9-1.1 0-2 .6-2 1.4 0 2 4 1 4 3 0 .8-.9 1.4-2 1.4-.9 0-1.6-.3-2-.9" />
    </>
  ),
  audit: (
    <>
      <rect x="4" y="3.5" width="12" height="13.5" rx="1.5" />
      <path d="M7.5 8h5M7.5 11h5M7.5 14h3" />
    </>
  ),
  providers: (
    <>
      <circle cx="7" cy="13" r="3" />
      <path d="M9.2 10.8 16 4M13.5 6.5l2 2M11.5 8.5l1.5 1.5" />
    </>
  ),
  members: (
    <>
      <circle cx="8" cy="7" r="2.5" />
      <path d="M3.5 16c0-2.5 2-4.5 4.5-4.5s4.5 2 4.5 4.5" />
      <circle cx="14" cy="8" r="2" />
      <path d="M14.5 11.8c1.7.3 3 1.8 3 3.7" />
    </>
  ),
  notify: <path d="M5.5 14V9a4.5 4.5 0 0 1 9 0v5l1.5 1.5H4zM8.5 17.5h3" />,
  plan: (
    <>
      <rect x="3" y="5" width="14" height="10" rx="2" />
      <path d="M3 9h14M6 12.5h3" />
    </>
  ),
  settings: (
    <>
      <path d="M3.5 6h2M8.6 6h7.9M3.5 10h7.9M14.6 10h1.9M3.5 14h2.9M9.6 14h6.9" />
      <circle cx="7" cy="6" r="1.6" />
      <circle cx="13" cy="10" r="1.6" />
      <circle cx="8" cy="14" r="1.6" />
    </>
  ),
  account: (
    <>
      <circle cx="10" cy="7" r="3" />
      <path d="M4 16.5c.5-3 3-5 6-5s5.5 2 6 5" />
    </>
  ),
  operator: <path d="M10 3l6 2.2v4.6c0 3.4-2.5 6.1-6 7.2-3.5-1.1-6-3.8-6-7.2V5.2z" />,
  language: (
    <>
      <circle cx="10" cy="10" r="7" />
      <path d="M3 10h14M10 3c2 2 3 4.5 3 7s-1 5-3 7c-2-2-3-4.5-3-7s1-5 3-7" />
    </>
  ),
  signout: <path d="M8 4H5.5A1.5 1.5 0 0 0 4 5.5v9A1.5 1.5 0 0 0 5.5 16H8M12 6.5 15.5 10 12 13.5M15.5 10H8" />,
  panel: (
    <>
      <rect x="3" y="4" width="14" height="12" rx="2" />
      <path d="M8 4v12" />
    </>
  ),
  menu: <path d="M4 6h12M4 10h12M4 14h12" />,
  close: <path d="M5 5l10 10M15 5L5 15" />,
  plus: <path d="M10 4v12M4 10h12" />,
  chevrons: <path d="M7 8l3-3 3 3M7 12l3 3 3-3" />,
  orbit: (
    <>
      <ellipse cx="10" cy="10" rx="7" ry="3.5" transform="rotate(-30 10 10)" />
      <circle cx="10" cy="10" r="1.8" />
    </>
  ),
  back: <path d="M16 10H4.5M9 5.5 4.5 10 9 14.5" />,
  key: (
    <>
      <circle cx="7" cy="12" r="3" />
      <path d="M9.2 9.8 16 3M13.5 6.5l2 2M11.5 8.5l1.5 1.5" />
    </>
  ),
  site: (
    <>
      <rect x="3" y="4" width="14" height="12" rx="2" />
      <path d="M3 8h14M5.7 6h.01M8 6h.01" />
    </>
  ),
  chat: <path d="M4 4.5h12M4 8.5h12M4 12.5h7M4 16.5h4" />,
  pulse: <path d="M2.5 10h3l2-5 3.5 10 2-5h4.5" />,
  history: (
    <>
      <circle cx="10" cy="10" r="6.5" />
      <path d="M10 6.5V10l2.5 1.5" />
    </>
  ),
  bolt: <path d="M11 2.5 4.5 11H10l-1 6.5L15.5 9H10z" />,
  code: <path d="M7 6 3 10l4 4M13 6l4 4-4 4M11.2 4.5 8.8 15.5" />,
  versions: <path d="M10 3 3 6.5 10 10l7-3.5zM3 10l7 3.5 7-3.5M3 13.5 10 17l7-3.5" />,
  file: (
    <>
      <path d="M5.5 3h6L15 6.5V16a1 1 0 0 1-1 1H5.5a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1z" />
      <path d="M11 3v4h4M7 11h6M7 14h4" />
    </>
  ),
  search: (
    <>
      <circle cx="9" cy="9" r="5" />
      <path d="m13 13 3.5 3.5" />
    </>
  ),
  templates: (
    <>
      <rect x="3.5" y="3.5" width="5.5" height="5.5" rx="1.2" />
      <rect x="11" y="3.5" width="5.5" height="5.5" rx="1.2" />
      <rect x="3.5" y="11" width="5.5" height="5.5" rx="1.2" />
      <path d="M13.8 11v5.5M11 13.8h5.5" />
    </>
  ),
  drop: <path d="M10 2.5C12.5 6 15.5 8.5 15.5 12a5.5 5.5 0 0 1-11 0C4.5 8.5 7.5 6 10 2.5z" />,
};

export type IconName = keyof typeof paths;

export function Icon({ name }: { name: IconName }) {
  return (
    <svg
      width="20"
      height="20"
      viewBox="0 0 20 20"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.6"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
    >
      {paths[name]}
    </svg>
  );
}

export function ThemeIcon({ choice }: { choice: string }) {
  return (
    <svg width="20" height="20" viewBox="0 0 20 20" aria-hidden="true">
      <circle cx="10" cy="10" r="7" fill="none" stroke="currentColor" strokeWidth="1.6" />
      {choice === "dark" && <path d="M10 3a7 7 0 0 0 0 14z" fill="currentColor" />}
      {choice === "light" && <circle cx="10" cy="10" r="3" fill="currentColor" />}
      {choice === "system" && <path d="M10 3a7 7 0 0 1 0 14z" fill="currentColor" opacity="0.5" />}
    </svg>
  );
}
