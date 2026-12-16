-- The member's own base role, remembered while they hold a custom role, so that
-- clearing (or deleting) the custom role puts it back instead of leaving them
-- with the custom role's base. NULL when the member holds no custom role.
ALTER TABLE orbit_members ADD COLUMN role_before_custom TEXT;

-- Members who already hold a custom role have no history; the safest default
-- is their current role (the custom role's base), so clearing the role never
-- raises them above what they have now.
UPDATE orbit_members SET role_before_custom = role WHERE custom_role_id IS NOT NULL;
