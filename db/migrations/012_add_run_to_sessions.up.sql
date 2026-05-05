ALTER TABLE sessions DROP CONSTRAINT sessions_workspace_save_unique;
ALTER TABLE sessions ADD COLUMN run_id UUID NOT NULL REFERENCES runs(id) ON DELETE CASCADE;
ALTER TABLE sessions ADD COLUMN build_id UUID NOT NULL REFERENCES builds(id);
ALTER TABLE sessions ADD CONSTRAINT sessions_run_save_build_unique UNIQUE (run_id, save_id, build_id);
