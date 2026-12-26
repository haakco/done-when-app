-- 004_run_notes_composite_pk.sql: Scope meeting_run_notes primary key to (run_id, id)
-- so distinct runs and owners can reuse deterministic client note IDs (e.g. note-<path>).

DO $$
DECLARE
    pk_name TEXT;
    pk_cols TEXT[];
BEGIN
    SELECT c.conname,
           ARRAY(
               SELECT a.attname
               FROM unnest(c.conkey) WITH ORDINALITY AS k(attnum, ord)
               JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = k.attnum
               ORDER BY k.ord
           )
    INTO pk_name, pk_cols
    FROM pg_constraint c
    WHERE c.conrelid = 'meeting_run_notes'::regclass
      AND c.contype = 'p';

    IF pk_cols IS DISTINCT FROM ARRAY['run_id', 'id'] THEN
        IF pk_name IS NOT NULL THEN
            EXECUTE format('ALTER TABLE meeting_run_notes DROP CONSTRAINT %I', pk_name);
        END IF;
        ALTER TABLE meeting_run_notes
            ADD CONSTRAINT meeting_run_notes_pkey PRIMARY KEY (run_id, id);
    END IF;
END $$;
