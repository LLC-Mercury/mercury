-- Deleting an app, a plugin endpoint or a connector leaves no rows behind.
--
-- The rule: a table that names its parent with one kind of id has a foreign key
-- with ON DELETE CASCADE. A column that holds one of several kinds (app_id is
-- an assistant, a flow or, for IP policies, a plugin endpoint) cannot have
-- one, so a delete trigger clears it (as 0011 does for sites, feedback and
-- annotations). A store test scans every table for ids of deleted parents.

CREATE FUNCTION app_row_cleanup() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM app_moderation WHERE app_id = OLD.id;
    DELETE FROM ip_policy_apps WHERE app_id = OLD.id;
    DELETE FROM marketplace_installs WHERE ref_kind = 'app' AND ref_id = OLD.id;
    RETURN OLD;
END $$;
CREATE TRIGGER assistants_app_cleanup AFTER DELETE ON assistants FOR EACH ROW EXECUTE FUNCTION app_row_cleanup();
CREATE TRIGGER flows_app_cleanup AFTER DELETE ON flows FOR EACH ROW EXECUTE FUNCTION app_row_cleanup();

CREATE FUNCTION plugin_endpoint_cleanup() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM ip_policy_apps WHERE app_id = OLD.id;
    RETURN OLD;
END $$;
CREATE TRIGGER plugin_endpoints_cleanup AFTER DELETE ON plugin_endpoints FOR EACH ROW EXECUTE FUNCTION plugin_endpoint_cleanup();

CREATE FUNCTION connector_row_cleanup() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM plugin_debug_calls WHERE connector_id = OLD.id;
    DELETE FROM marketplace_installs WHERE ref_kind = 'connector' AND ref_id = OLD.id;
    RETURN OLD;
END $$;
CREATE TRIGGER connectors_cleanup AFTER DELETE ON connectors FOR EACH ROW EXECUTE FUNCTION connector_row_cleanup();

-- Rows that earlier deletions left behind.
DELETE FROM app_moderation WHERE app_id NOT IN (SELECT id FROM assistants) AND app_id NOT IN (SELECT id FROM flows);
DELETE FROM ip_policy_apps WHERE app_id NOT IN (SELECT id FROM assistants) AND app_id NOT IN (SELECT id FROM flows)
    AND app_id NOT IN (SELECT id FROM plugin_endpoints);
DELETE FROM plugin_debug_calls WHERE connector_id NOT IN (SELECT id FROM connectors);
DELETE FROM marketplace_installs WHERE ref_kind = 'connector' AND ref_id NOT IN (SELECT id FROM connectors);
DELETE FROM marketplace_installs WHERE ref_kind = 'app' AND ref_id NOT IN (SELECT id FROM assistants) AND ref_id NOT IN (SELECT id FROM flows);
