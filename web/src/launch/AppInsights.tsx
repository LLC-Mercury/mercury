import { lazy, Suspense } from "react";
import type { Orbit } from "../api";
import type { AppKind } from "./client";

// Insights is a big chunk and only the logs and metrics sections of an app need it.
const Logs = lazy(() => import("./Insights").then((x) => ({ default: x.AppLogs })));
const Metrics = lazy(() => import("./Insights").then((x) => ({ default: x.AppMetrics })));

/** The conversations (or runs) of one app, the same list the orbit's Insights page shows. */
export function AppLogsPage({ orbit, appId, kind }: { orbit: Orbit; appId: string; kind?: AppKind }) {
  return (
    <Suspense fallback={null}>
      <Logs orbit={orbit} appId={appId} kind={kind} />
    </Suspense>
  );
}

/** The numbers of one app, with the days picker. */
export function AppMetricsPage({ orbit, appId }: { orbit: Orbit; appId: string }) {
  return (
    <Suspense fallback={null}>
      <Metrics orbit={orbit} appId={appId} />
    </Suspense>
  );
}
