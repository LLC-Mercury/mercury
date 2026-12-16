import { Icon } from "./icons";
import { Menu, type MenuItem } from "./Menu";
import { useShellText } from "./shellStrings";

/**
 * The Publish button of an editor with a caret beside it: publish, open the web
 * app, go to the access points, and what else an app offers. Without `publish`
 * (a viewer) only the caret shows.
 */
export function PublishMenu(props: {
  publish?: { label: string; title?: string; disabled: boolean; onClick: () => void };
  items: MenuItem[];
}) {
  const { publish, items } = props;
  const st = useShellText();
  return (
    <span className="publish-split">
      {publish && (
        <button className="btn btn-primary" title={publish.title} disabled={publish.disabled} onClick={publish.onClick}>
          {publish.label}
        </button>
      )}
      <Menu items={items} className={publish ? "btn btn-primary publish-caret" : "btn btn-quiet publish-caret"} label={st.publishMenu} align="end">
        <Icon name="chevron" />
      </Menu>
    </span>
  );
}
