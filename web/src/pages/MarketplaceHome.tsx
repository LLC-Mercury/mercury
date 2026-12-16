import { useEffect, useState } from "react";
import { api, type Orbit, type Provider } from "../api";
import { appPath, navigate } from "../router";
import { TemplateGallery } from "../templates/Templates";

/**
 * Marketplace. A stand-in that shows the template gallery until the real page
 * arrives; it takes only the orbit and loads the rest itself, so the page can be
 * replaced as a whole.
 */
export function MarketplaceHome({ orbit }: { orbit: Orbit }) {
  const [providers, setProviders] = useState<Provider[]>([]);
  useEffect(() => {
    api.providers(orbit.id).then(setProviders, () => setProviders([]));
  }, [orbit.id]);
  return (
    <TemplateGallery
      inline
      orbit={orbit}
      providers={providers}
      onClose={() => undefined}
      onOpen={(_, id) => navigate(appPath(orbit.id, id))}
      onCreated={() => undefined}
    />
  );
}
