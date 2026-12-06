ALTER TABLE execution_run ADD COLUMN recovery_of INTEGER REFERENCES execution_run(id);
ALTER TABLE execution_run ADD COLUMN recovery_status TEXT
    CHECK (recovery_status IS NULL OR (recovery_status IN ('recovered', 'needs_intervention') AND recovery_of IS NOT NULL));
