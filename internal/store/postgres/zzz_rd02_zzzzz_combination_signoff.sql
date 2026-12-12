ALTER TABLE bean_v2_combination_evidence
    ADD COLUMN accepted_by text,
    ADD COLUMN accepted_at timestamptz,
    ADD CONSTRAINT bean_v2_combination_accepted_owner_check CHECK (
        (accepted_by IS NULL AND accepted_at IS NULL) OR
        (accepted_by IS NOT NULL AND accepted_by = 'owner' AND accepted_at IS NOT NULL AND checks_passed)
    );

CREATE UNIQUE INDEX bean_v2_combination_one_accept_per_plan
    ON bean_v2_combination_evidence (project_id, plan_revision)
    WHERE accepted_at IS NOT NULL;
