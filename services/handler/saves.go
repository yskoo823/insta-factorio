package handler

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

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

		key := fmt.Sprintf("%s/%s/%s.zip", userID, workspaceID, saveName)
		if _, err := s3Client.PutObject(r.Context(), &s3.PutObjectInput{
			Bucket: aws.String(savesBucket),
			Key:    aws.String(key),
			Body:   file,
		}); err != nil {
			slog.Error("failed to upload save", "workspace_id", workspaceID, "user_id", userID, "name", saveName, "error", err)
			http.Error(w, "failed to upload save", http.StatusInternalServerError)
			return
		}

		slog.Info("save uploaded", "workspace_id", workspaceID, "user_id", userID, "name", saveName, "key", key)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]string{"name": saveName})
	}
}

func ListSaves(s3Client *s3.Client, savesBucket string, db *sql.DB) http.HandlerFunc {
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

		prefix := fmt.Sprintf("%s/%s/", userID, workspaceID)
		out, err := s3Client.ListObjectsV2(r.Context(), &s3.ListObjectsV2Input{
			Bucket: aws.String(savesBucket),
			Prefix: aws.String(prefix),
		})
		if err != nil {
			slog.Error("failed to list saves", "workspace_id", workspaceID, "user_id", userID, "error", err)
			http.Error(w, "failed to list saves", http.StatusInternalServerError)
			return
		}

		names := []string{}
		for _, obj := range out.Contents {
			key := *obj.Key
			// strip prefix and .zip suffix
			name := key[len(prefix):]
			if len(name) > 4 && name[len(name)-4:] == ".zip" {
				name = name[:len(name)-4]
			}
			names = append(names, name)
		}

		slog.Info("saves listed", "workspace_id", workspaceID, "user_id", userID, "count", len(names))
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(names)
	}
}
