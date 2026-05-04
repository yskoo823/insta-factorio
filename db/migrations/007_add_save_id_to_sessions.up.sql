TRUNCATE sessions;
ALTER TABLE sessions ADD COLUMN save_id UUID NOT NULL REFERENCES saves(id);
ALTER TABLE sessions ADD CONSTRAINT sessions_workspace_save_unique UNIQUE (workspace_id, save_id);
