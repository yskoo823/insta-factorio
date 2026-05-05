ALTER TABLE sessions DROP CONSTRAINT sessions_run_save_build_unique;
ALTER TABLE sessions DROP COLUMN build_id;
ALTER TABLE sessions DROP COLUMN run_id;
ALTER TABLE sessions ADD CONSTRAINT sessions_workspace_save_unique UNIQUE (workspace_id, save_id);
