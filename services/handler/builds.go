package handler

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"time"
)

type buildEntry struct {
	ID        string    `json:"id"`
	Game      string    `json:"game"`
	Version   string    `json:"version"`
	Image     string    `json:"image"`
	CreatedAt time.Time `json:"created_at"`
}

func ListBuilds(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rows, err := db.QueryContext(r.Context(),
			`SELECT id, game, version, image, created_at FROM builds ORDER BY game, version`,
		)
		if err != nil {
			slog.Error("failed to list builds", "error", err)
			http.Error(w, fmt.Sprintf("failed to list builds: %v", err), http.StatusInternalServerError)
			return
		}
		defer rows.Close()

		builds := []buildEntry{}
		for rows.Next() {
			var b buildEntry
			if err := rows.Scan(&b.ID, &b.Game, &b.Version, &b.Image, &b.CreatedAt); err != nil {
				slog.Error("failed to scan build row", "error", err)
				http.Error(w, "failed to read builds", http.StatusInternalServerError)
				return
			}
			builds = append(builds, b)
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(builds)
	}
}
