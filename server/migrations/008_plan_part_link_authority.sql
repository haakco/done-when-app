-- 008_plan_part_link_authority.sql: Remember which plan parts were authorised by a link.
-- Deleting a link sets part_link_id to NULL, which used to look the same as a part that needs no link
-- because the plan's owner owns it. The default keeps inserts from the previous release valid.

ALTER TABLE dw_plan_parts
    ADD COLUMN IF NOT EXISTS via_link BOOLEAN NOT NULL DEFAULT FALSE;

UPDATE dw_plan_parts SET via_link = TRUE WHERE part_link_id IS NOT NULL AND NOT via_link;
