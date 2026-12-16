import { useEffect, useState } from "react";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { useShellText } from "../shell/shellStrings";
import { launchApi, type Site } from "./client";
import { ReadyAnswers } from "./SitePanel";

/**
 * The annotations of one app as a section of its own: the switch, the match
 * threshold and the list of ready answers. (Before, they sat inside the page settings.)
 */
export function AnnotationsPage({ orbitId, appId, canEdit }: { orbitId: string; appId: string; canEdit: boolean }) {
  const { t } = useI18n();
  const st = useShellText();
  const [site, setSite] = useState<Site | null>(null);
  const [error, setError] = useState<string | null>(null);
  useEffect(() => {
    launchApi.site(orbitId, appId).then(setSite, (e) => setError(errorText(t, e)));
  }, [orbitId, appId, t]);
  return (
    <div className="annotations-page">
      <p className="lead section-lead">{st.annotationsLead}</p>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      {site && <ReadyAnswers orbitId={orbitId} appId={appId} canEdit={canEdit} site={site} onSite={setSite} />}
    </div>
  );
}
