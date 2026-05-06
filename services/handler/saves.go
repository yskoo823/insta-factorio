package handler

import (
	"archive/zip"
	"bytes"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"net/http"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

type saveEntry struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Version   string    `json:"version,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

func UploadSave(s3Client *s3.Client, savesBucket string, db *sql.DB) http.HandlerFunc {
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

		if err := r.ParseMultipartForm(64 << 20); err != nil {
			http.Error(w, "invalid multipart form", http.StatusBadRequest)
			return
		}

		saveName := r.FormValue("name")
		if saveName == "" {
			http.Error(w, "name is required", http.StatusBadRequest)
			return
		}

		file, _, err := r.FormFile("file")
		if err != nil {
			http.Error(w, "file is required", http.StatusBadRequest)
			return
		}
		defer file.Close()

		data, err := io.ReadAll(file)
		if err != nil {
			http.Error(w, "failed to read file", http.StatusBadRequest)
			return
		}

		version, err := parseSaveVersion(data)
		if err != nil {
			http.Error(w, fmt.Sprintf("failed to parse save version: %v", err), http.StatusBadRequest)
			return
		}

		key := fmt.Sprintf("%s/%s/%s.zip", userID, workspaceID, saveName)
		if _, err := s3Client.PutObject(r.Context(), &s3.PutObjectInput{
			Bucket:        aws.String(savesBucket),
			Key:           aws.String(key),
			Body:          bytes.NewReader(data),
			ContentLength: aws.Int64(int64(len(data))),
		}); err != nil {
			slog.Error("failed to upload save", "workspace_id", workspaceID, "user_id", userID, "name", saveName, "error", err)
			http.Error(w, "failed to upload save", http.StatusInternalServerError)
			return
		}

		var save saveEntry
		if err := db.QueryRowContext(r.Context(),
			`INSERT INTO saves (workspace_id, name, version) VALUES ($1, $2, $3)
			 ON CONFLICT (workspace_id, name) DO UPDATE SET created_at = NOW(), version = EXCLUDED.version
			 RETURNING id, name, version, created_at`,
			workspaceID, saveName, version,
		).Scan(&save.ID, &save.Name, &save.Version, &save.CreatedAt); err != nil {
			slog.Error("failed to record save", "workspace_id", workspaceID, "user_id", userID, "name", saveName, "error", err)
			http.Error(w, "failed to record save", http.StatusInternalServerError)
			return
		}

		slog.Info("save uploaded", "save_id", save.ID, "workspace_id", workspaceID, "user_id", userID, "name", saveName, "version", version, "key", key)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(save)
	}
}

func parseSaveVersion(data []byte) (string, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", fmt.Errorf("not a valid zip: %w", err)
	}
	for _, f := range zr.File {
		if strings.HasSuffix(f.Name, "/level-init.dat") {
			rc, err := f.Open()
			if err != nil {
				return "", fmt.Errorf("failed to open level.dat: %w", err)
			}
			defer rc.Close()
			var major, minor, patch uint16
			if err := binary.Read(rc, binary.LittleEndian, &major); err != nil {
				return "", fmt.Errorf("failed to read major version: %w", err)
			}
			if err := binary.Read(rc, binary.LittleEndian, &minor); err != nil {
				return "", fmt.Errorf("failed to read minor version: %w", err)
			}
			if err := binary.Read(rc, binary.LittleEndian, &patch); err != nil {
				return "", fmt.Errorf("failed to read patch version: %w", err)
			}
			return fmt.Sprintf("%d.%d.%d", major, minor, patch), nil
		}
	}
	return "", fmt.Errorf("level-init.dat not found in save")
}

func DeleteSave(s3Client *s3.Client, savesBucket string, db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		workspaceID := r.PathValue("id")
		saveID := r.PathValue("save_id")
		userID, _ := UserIDFromContext(r.Context())

		var saveName string
		err := db.QueryRowContext(r.Context(),
			`SELECT s.name FROM saves s
			 JOIN workspaces w ON w.id = s.workspace_id
			 WHERE s.id = $1 AND w.id = $2 AND w.user_id = $3`,
			saveID, workspaceID, userID,
		).Scan(&saveName)
		if err == sql.ErrNoRows {
			http.Error(w, "save not found", http.StatusNotFound)
			return
		}
		if err != nil {
			slog.Error("failed to look up save", "save_id", saveID, "workspace_id", workspaceID, "error", err)
			http.Error(w, "failed to look up save", http.StatusInternalServerError)
			return
		}

		key := fmt.Sprintf("%s/%s/%s.zip", userID, workspaceID, saveName)
		if _, err := s3Client.DeleteObject(r.Context(), &s3.DeleteObjectInput{
			Bucket: aws.String(savesBucket),
			Key:    aws.String(key),
		}); err != nil {
			slog.Error("failed to delete save from s3", "save_id", saveID, "key", key, "error", err)
			http.Error(w, "failed to delete save", http.StatusInternalServerError)
			return
		}

		if _, err := db.ExecContext(r.Context(), `DELETE FROM saves WHERE id = $1`, saveID); err != nil {
			slog.Error("failed to delete save row", "save_id", saveID, "error", err)
			http.Error(w, "failed to delete save", http.StatusInternalServerError)
			return
		}

		slog.Info("save deleted", "save_id", saveID, "workspace_id", workspaceID, "user_id", userID, "name", saveName)
		w.WriteHeader(http.StatusNoContent)
	}
}

func ListSaves(db *sql.DB) http.HandlerFunc {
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
			`SELECT id, name, version, created_at FROM saves WHERE workspace_id = $1 ORDER BY created_at DESC`,
			workspaceID,
		)
		if err != nil {
			slog.Error("failed to list saves", "workspace_id", workspaceID, "user_id", userID, "error", err)
			http.Error(w, "failed to list saves", http.StatusInternalServerError)
			return
		}
		defer rows.Close()

		saves := []saveEntr y{}
		for rows.Next() {
			var s saveEntry
			var version sql.NullString
			if err := rows.Scan(&s.ID, &s.Name, &version, &s.CreatedAt); err != nil {
				slog.Error("failed to scan save row", "workspace_id", workspaceID, "user_id", userID, "error", err)
				http.Error(w, "failed to read saves", http.StatusInternalServerError)
				return
			}
			s.Version = version.String
			saves = append(saves, s)
		}

		slog.Info("saves listed", "workspace_id", workspaceID, "user_id", userID, "count", len(saves))
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(saves)
	}
}
