import { AnimatePresence, m } from "motion/react";
import { useState, type Ref } from "react";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { launchApi, type ImportResult } from "./client";
import { useLaunchText } from "./strings";

/** ImportBlueprint creates an app from a blueprint file and says what it could not match. */
export function ImportBlueprint({
  orbitId,
  onDone,
  inputRef,
  hideButton = false,
}: {
  orbitId: string;
  onDone: () => void;
  /** The file input, for a menu that opens the picker itself. */
  inputRef?: Ref<HTMLInputElement>;
  /** Show no button of its own: only the file input and the result. */
  hideButton?: boolean;
}) {
  const lt = useLaunchText();
  const { t } = useI18n();
  const [result, setResult] = useState<ImportResult | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  async function pick(file: File | undefined) {
    if (!file) return;
    setBusy(true);
    setError(null);
    setResult(null);
    try {
      const r = await launchApi.importBlueprint(orbitId, await file.text());
      setResult(r);
      onDone();
    } catch (e) {
      setError(errorText(t, e));
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="blueprint-import">
      <label className={hideButton ? "file-pick is-hidden" : "btn-text file-pick"} aria-disabled={busy}>
        {!hideButton && lt.importBlueprint}
        <input
          ref={inputRef}
          type="file"
          aria-label={hideButton ? lt.importBlueprint : undefined}
          accept=".yaml,.yml,application/yaml,text/yaml"
          disabled={busy}
          onChange={(e) => (pick(e.target.files?.[0]), (e.target.value = ""))}
        />
      </label>
      <AnimatePresence>
        {result && (
          <m.div className="blueprint-result" initial={{ opacity: 0, y: -4 }} animate={{ opacity: 1, y: 0 }} exit={{ opacity: 0 }}>
            <p>{lt.imported(result.name)}</p>
            {result.warnings.length > 0 && (
              <>
                <p className="muted">{lt.importWarnings}</p>
                <ul>
                  {result.warnings.map((w, i) => (
                    <li key={i}>
                      {w.what === "site"
                        ? w.name === "voice"
                          ? lt.warnVoice
                          : lt.warnSite(w.message ?? "")
                        : w.matched_name
                          ? lt.warnMatched(lt.what[w.what] ?? w.what, w.name, w.matched_name)
                          : lt.warnMissing(lt.what[w.what] ?? w.what, w.name)}
                    </li>
                  ))}
                </ul>
              </>
            )}
          </m.div>
        )}
      </AnimatePresence>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
    </div>
  );
}
