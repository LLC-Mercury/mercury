import "@fontsource-variable/unbounded";
import "@fontsource-variable/golos-text";
import "./styles.css";

import { domAnimation, LazyMotion, MotionConfig } from "motion/react";
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { App } from "./App";
import { I18nProvider } from "./i18n";

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <I18nProvider>
      {/* LazyMotion with `m` components keeps Motion's bundle small; "user" honours reduced motion. */}
      <LazyMotion features={domAnimation} strict>
        <MotionConfig reducedMotion="user">
          <App />
        </MotionConfig>
      </LazyMotion>
    </I18nProvider>
  </StrictMode>,
);
