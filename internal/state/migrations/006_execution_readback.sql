ALTER TABLE execution_operation ADD COLUMN readback_snapshot INTEGER REFERENCES snapshot(id);
ALTER TABLE execution_operation ADD COLUMN readback_status TEXT
    CHECK ((readback_status IS NULL) = (readback_snapshot IS NULL)
        AND (readback_status IS NULL OR readback_status IN ('applied', 'not_applied')));
