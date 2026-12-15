import { useEffect, useState } from "react";

export type ThemeChoice = "system" | "light" | "dark";

const order: ThemeChoice[] = ["system", "light", "dark"];

function apply(choice: ThemeChoice) {
  const root = document.documentElement;
  if (choice === "system") root.removeAttribute("data-theme");
  else root.setAttribute("data-theme", choice);
}

export function useTheme() {
  const [choice, setChoice] = useState<ThemeChoice>(() => {
    const v = localStorage.getItem("mercury.theme");
    return v === "light" || v === "dark" ? v : "system";
  });
  useEffect(() => {
    apply(choice);
    localStorage.setItem("mercury.theme", choice);
  }, [choice]);
  const cycle = () => setChoice((c) => order[(order.indexOf(c) + 1) % order.length]);
  return { choice, cycle };
}
