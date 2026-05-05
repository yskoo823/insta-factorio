package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
)

type workspaceEntry struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
}

func CreateWorkspace(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Name string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid request body", http.StatusBadRequest)
			return
		}
		if req.Name == "" {
			http.Error(w, "name is required", http.StatusBadRequest)
			return
		}

		userID, _ := UserIDFromContext(r.Context())

		var ws workspaceEntry
		if err := db.QueryRowContext(r.Context(),
			`INSERT INTO workspaces (user_id, name) VALUES ($1, $2) RETURNING id, name, created_at`,
			userID, req.Name,
		).Scan(&ws.ID, &ws.Name, &ws.CreatedAt); err != nil {
			slog.Error("failed to create workspace", "user_id", userID, "name", req.Name, "error", err)
			http.Error(w, "failed to create workspace", http.StatusInternalServerError)
			return
		}

		slog.Info("workspace created", "workspace_id", ws.ID, "user_id", userID, "name", ws.Name)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(ws)
	}
}

func ListWorkspaces(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, _ := UserIDFromContext(r.Context())

		rows, err := db.QueryContext(r.Context(),
			`SELECT id, name, created_at FROM workspaces WHERE user_id = $1 ORDER BY created_at DESC`,
			userID,
		)
		if err != nil {
			slog.Error("failed to list workspaces", "user_id", userID, "error", err)
			http.Error(w, "failed to list workspaces", http.StatusInternalServerError)
			return
		}
		defer rows.Close()

		workspaces := []workspaceEntry{}
		for rows.Next() {
			var ws workspaceEntry
			if err := rows.Scan(&ws.ID, &ws.Name, &ws.CreatedAt); err != nil {
				slog.Error("failed to scan workspace row", "user_id", userID, "error", err)
				http.Error(w, "failed to read workspaces", http.StatusInternalServerError)
				return
			}
			workspaces = append(workspaces, ws)
		}

		slog.Info("workspaces listed", "user_id", userID, "count", len(workspaces))
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(workspaces)
	}
}

func DeleteWorkspace(s3Client *s3.Client, savesBucket string, db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		workspaceID := r.PathValue("id")
		userID, _ := UserIDFromContext(r.Context())

		var count int
		if err := db.QueryRowContext(r.Context(),
			`SELECT COUNT(*) FROM sessions WHERE workspace_id = $1`, workspaceID,
		).Scan(&count); err != nil {
			slog.Error("failed to check sessions for workspace", "workspace_id", workspaceID, "error", err)
			http.Error(w, "failed to check sessions", http.StatusInternalServerError)
			return
		}
		if count > 0 {
			slog.Info("workspace delete blocked: active sessions", "workspace_id", workspaceID, "session_count", count)
			http.Error(w, "workspace has active sessions", http.StatusConflict)
			return
		}

		if err := deleteWorkspaceSaves(r.Context(), s3Client, savesBucket, userID, workspaceID); err != nil {
			slog.Error("failed to delete saves from s3", "workspace_id", workspaceID, "user_id", userID, "error", err)
			http.Error(w, "failed to delete saves", http.StatusInternalServerError)
			return
		}

		result, err := db.ExecContext(r.Context(),
			`DELETE FROM workspaces WHERE id = $1 AND user_id = $2`, workspaceID, userID,
		)
		if err != nil {
			slog.Error("failed to delete workspace", "workspace_id", workspaceID, "error", err)
			http.Error(w, "failed to delete workspace", http.StatusInternalServerError)
			return
		}
		if n, _ := result.RowsAffected(); n == 0 {
			http.Error(w, "workspace not found", http.StatusNotFound)
			return
		}

		slog.Info("workspace deleted", "workspace_id", workspaceID, "user_id", userID)
		w.WriteHeader(http.StatusNoContent)
	}
}

func deleteWorkspaceSaves(ctx context.Context, s3Client *s3.Client, bucket, userID, workspaceID string) error {
	prefix := fmt.Sprintf("%s/%s/", userID, workspaceID)
	paginator := s3.NewListObjectsV2Paginator(s3Client, &s3.ListObjectsV2Input{
		Bucket: aws.String(bucket),
		Prefix: aws.String(prefix),
	})
	for paginator.HasMorePages() {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			return fmt.Errorf("list saves: %w", err)
		}
		if len(page.Contents) == 0 {
			continue
		}
		objects := make([]s3types.ObjectIdentifier, len(page.Contents))
		for i, obj := range page.Contents {
			objects[i] = s3types.ObjectIdentifier{Key: obj.Key}
		}
		if _, err := s3Client.DeleteObjects(ctx, &s3.DeleteObjectsInput{
			Bucket: aws.String(bucket),
			Delete: &s3types.Delete{Objects: objects, Quiet: aws.Bool(true)},
		}); err != nil {
			return fmt.Errorf("delete saves: %w", err)
		}
	}
	return nil
}

func ListSessions(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		workspaceID := r.PathValue("id")
		userID, _ := UserIDFromContext(r.Context())

		var exists bool
		db.QueryRowContext(r.Context(),
			`SELECT EXISTS(SELECT 1 FROM workspaces WHERE id = $1 AND user_id = $2)`,
			workspaceID, userID,
		).Scan(&exists)
		if !exists {
			http.Error(w, "workspace not found", http.StatusNotFound)
			return
		}

		rows, err := db.QueryContext(r.Context(),
			`SELECT id, name, status, error, gateway_port, created_at FROM sessions WHERE workspace_id = $1 ORDER BY created_at DESC`,
			workspaceID,
		)
		if err != nil {
			slog.Error("failed to list sessions", "workspace_id", workspaceID, "error", err)
			http.Error(w, "failed to list sessions", http.StatusInternalServerError)
			return
		}
		defer rows.Close()

		type sessionEntry struct {
			ID          string    `json:"id"`
			Name        string    `json:"name"`
			Status      string    `json:"status"`
			Error       string    `json:"error,omitempty"`
			GatewayPort *int      `json:"gateway_port,omitempty"`
			CreatedAt   time.Time `json:"created_at"`
		}
		sessions := []sessionEntry{}
		for rows.Next() {
			var s sessionEntry
			var errMsg sql.NullString
			var port sql.NullInt32
			if err := rows.Scan(&s.ID, &s.Name, &s.Status, &errMsg, &port, &s.CreatedAt); err != nil {
				slog.Error("failed to scan session row", "workspace_id", workspaceID, "error", err)
				http.Error(w, "failed to read sessions", http.StatusInternalServerError)
				return
			}
			s.Error = errMsg.String
			if port.Valid {
				p := int(port.Int32)
				s.GatewayPort = &p
			}
			sessions = append(sessions, s)
		}

		slog.Info("sessions listed", "workspace_id", workspaceID, "count", len(sessions))
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(sessions)
	}
}
