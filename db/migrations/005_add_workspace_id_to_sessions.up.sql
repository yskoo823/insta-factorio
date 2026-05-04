TRUNCATE sessions;
ALTER TABLE sessions ADD COLUMN workspace_id UUID NOT NULL REFERENCES workspaces(id);
