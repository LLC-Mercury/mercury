import { m } from "motion/react";
import { useMemo, useState } from "react";
import { plainSpecs } from "../components/VarForm";
import type { PageClient, PageInfo } from "../launch/client";
import { BatchRunner } from "./BatchRunner";
import { CompletionRunner } from "./CompletionRunner";
import { useTextGenText } from "./textGenStrings";

/**
 * The public page of a text generator: the form with its result, and a tab
 * that runs a CSV of rows as a batch. Rating follows the page's feedback switch.
 */
export function PublicCompletion({ client, page }: { client: PageClient; page: PageInfo }) {
  const x = useTextGenText();
  const [mode, setMode] = useState<"one" | "batch">("one");
  const specs = useMemo(() => page.variable_specs ?? plainSpecs(page.variables ?? []), [page.variable_specs, page.variables]);
  return (
    <div className="public-form">
      <div className="tabs public-tabs" role="tablist">
        {(["one", "batch"] as const).map((id) => (
          <button key={id} role="tab" aria-selected={mode === id} onClick={() => setMode(id)}>
            {id === "one" ? x.one : x.batch}
            {mode === id && <m.span className="tab-rule" layoutId="public-tab-rule" transition={{ type: "spring", stiffness: 500, damping: 40 }} />}
          </button>
        ))}
      </div>
      {mode === "one" ? (
        <CompletionRunner split specs={specs} run={client.completion.run} rate={page.site.feedback ? (id, r) => client.rate(id, r) : undefined} />
      ) : (
        <BatchRunner specs={specs} client={client.completion} limit={page.batch_limit} />
      )}
    </div>
  );
}
