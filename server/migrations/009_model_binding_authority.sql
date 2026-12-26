-- 009_model_binding_authority.sql: Remember which model inputs the model's owner bound by owning the source.
-- Deleting a link sets source_link_id to NULL, which used to look the same as a source bound by ownership.
-- The default keeps inserts from the previous release valid. Older rows without a link cannot show whether they
-- once had one, so they count as bound by the owner, as before.

ALTER TABLE dw_uncertainty_model_input_bindings
    ADD COLUMN IF NOT EXISTS bound_by_owner BOOLEAN NOT NULL DEFAULT TRUE;

UPDATE dw_uncertainty_model_input_bindings SET bound_by_owner = FALSE WHERE source_link_id IS NOT NULL AND bound_by_owner;
