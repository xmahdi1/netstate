CREATE TABLE audit_event (
    workspace_id TEXT NOT NULL,
    sequence INTEGER NOT NULL CHECK (sequence > 0),
    time TEXT NOT NULL,
    actor TEXT NOT NULL,
    action TEXT NOT NULL,
    outcome TEXT NOT NULL CHECK (outcome IN ('allowed', 'denied', 'succeeded', 'failed', 'needs_intervention')),
    correlation_id TEXT NOT NULL,
    plan_id TEXT NOT NULL DEFAULT '',
    job_id TEXT NOT NULL DEFAULT '',
    run_id INTEGER NOT NULL DEFAULT 0 CHECK (run_id >= 0),
    approval_id TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (workspace_id, sequence)
) STRICT, WITHOUT ROWID;

CREATE VIEW job_event_audit AS
SELECT j.workspace_id, e.time, j.actor, 'job.' || j.kind || '.' || e.state AS action,
    CASE
        WHEN e.state = 'succeeded' THEN 'succeeded'
        WHEN e.state IN ('failed', 'canceled') THEN 'failed'
        WHEN e.state = 'needs_intervention' THEN 'needs_intervention'
        ELSE 'allowed'
    END AS outcome,
    j.id AS correlation_id,
    CASE WHEN j.kind = 'apply' THEN j.target ELSE j.plan_id END AS plan_id,
    j.id AS job_id,
    CASE WHEN j.kind = 'recovery_plan' THEN max(0, CAST(j.target AS INTEGER)) ELSE j.run_id END AS run_id,
    coalesce(a.id, '') AS approval_id,
    e.sequence AS job_sequence
FROM job_event AS e
JOIN job AS j ON j.id = e.job_id
LEFT JOIN job_approval AS a ON a.job_id = j.id AND a.workspace_id = j.workspace_id;

INSERT INTO audit_event (workspace_id, sequence, time, actor, action, outcome, correlation_id, plan_id, job_id, run_id, approval_id)
SELECT workspace_id, row_number() OVER (
    PARTITION BY workspace_id ORDER BY substr(time, 1, 19), rtrim(substr(time, 20), 'Z'), job_sequence, correlation_id
), time, actor, action, outcome, correlation_id, plan_id, job_id, run_id, approval_id
FROM (
    SELECT workspace_id, time, actor, action, outcome, correlation_id, plan_id, job_id, run_id, approval_id, job_sequence
    FROM job_event_audit
    UNION ALL
    SELECT workspace_id, issued_at, actor, 'approval.created', 'allowed', id, plan_id, '', 0, id, 0
    FROM job_approval
);

CREATE TRIGGER audit_job_transition AFTER INSERT ON job_event
BEGIN
    INSERT INTO audit_event (workspace_id, sequence, time, actor, action, outcome, correlation_id, plan_id, job_id, run_id, approval_id)
    SELECT workspace_id, (SELECT coalesce(max(sequence), 0) + 1 FROM audit_event WHERE workspace_id = event.workspace_id),
        time, actor, action, outcome, correlation_id, plan_id, job_id, run_id, approval_id
    FROM job_event_audit AS event
    WHERE job_id = NEW.job_id AND job_sequence = NEW.sequence;
END;

CREATE TRIGGER audit_job_approval AFTER INSERT ON job_approval
BEGIN
    INSERT INTO audit_event (workspace_id, sequence, time, actor, action, outcome, correlation_id, plan_id, approval_id)
    VALUES (NEW.workspace_id, (SELECT coalesce(max(sequence), 0) + 1 FROM audit_event WHERE workspace_id = NEW.workspace_id),
        NEW.issued_at, NEW.actor, 'approval.created', 'allowed', NEW.id, NEW.plan_id, NEW.id);
END;
