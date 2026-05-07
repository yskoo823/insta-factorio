package handler

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/google/uuid"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

var newRunID = uuid.NewString

type createRunRequest struct {
	Saves  []string `json:"saves"`
	Builds []string `json:"builds"`
}

type runSessionSummary struct {
	ID          string `json:"id"`
	SaveName    string `json:"save_name"`
	Build       string `json:"build"`
	Status      string `json:"status"`
	GatewayPort string `json:"gateway_port,omitempty"`
}

type createRunResponse struct {
	ID       string              `json:"id"`
	Sessions []runSessionSummary `json:"sessions"`
}

func CreateRun(client kubernetes.Interface, gatewayURL, savesBucket string, db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		workspaceID := r.PathValue("id")
		userID, _ := UserIDFromContext(r.Context())

		var workspaceName string
		err := db.QueryRowContext(r.Context(),
			`SELECT name FROM workspaces WHERE id = $1 AND user_id = $2`,
			workspaceID, userID,
		).Scan(&workspaceName)
		if err == sql.ErrNoRows {
			http.Error(w, "workspace not found", http.StatusNotFound)
			return
		}
		if err != nil {
			http.Error(w, fmt.Sprintf("failed to look up workspace: %v", err), http.StatusInternalServerError)
			return
		}

		var req createRunRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid request body", http.StatusBadRequest)
			return
		}
		if len(req.Saves) == 0 {
			http.Error(w, "saves is required", http.StatusBadRequest)
			return
		}
		if len(req.Builds) == 0 {
			http.Error(w, "builds is required", http.StatusBadRequest)
			return
		}

		saveIDs := make(map[string]string)
		for _, saveName := range req.Saves {
			var saveID string
			err = db.QueryRowContext(r.Context(),
				`SELECT id FROM saves WHERE workspace_id = $1 AND name = $2`,
				workspaceID, saveName,
			).Scan(&saveID)
			if err == sql.ErrNoRows {
				http.Error(w, fmt.Sprintf("save not found: %s", saveName), http.StatusNotFound)
				return
			}
			if err != nil {
				http.Error(w, fmt.Sprintf("failed to look up save: %v", err), http.StatusInternalServerError)
				return
			}
			saveIDs[saveName] = saveID
		}

		type buildInfo struct {
			game    string
			version string
			image   string
		}
		buildInfos := make(map[string]buildInfo)
		for _, buildID := range req.Builds {
			var info buildInfo
			err = db.QueryRowContext(r.Context(),
				`SELECT game, version, image FROM builds WHERE id = $1`,
				buildID,
			).Scan(&info.game, &info.version, &info.image)
			if err == sql.ErrNoRows {
				http.Error(w, fmt.Sprintf("build not found: %s", buildID), http.StatusNotFound)
				return
			}
			if err != nil {
				http.Error(w, fmt.Sprintf("failed to look up build: %v", err), http.StatusInternalServerError)
				return
			}
			buildInfos[buildID] = info
		}

		savesJSON, _ := json.Marshal(req.Saves)
		buildsJSON, _ := json.Marshal(req.Builds)

		runID := newRunID()
		if _, err := db.ExecContext(r.Context(),
			`INSERT INTO runs (id, workspace_id, saves, builds) VALUES ($1, $2, $3, $4)`,
			runID, workspaceID, savesJSON, buildsJSON,
		); err != nil {
			http.Error(w, fmt.Sprintf("failed to create run: %v", err), http.StatusInternalServerError)
			return
		}

		type entry struct {
			id       string
			saveName string
			build    string
			image    string
			podName  string
		}
		var entries []entry

		for _, saveName := range req.Saves {
			for _, buildID := range req.Builds {
				sessionID := newSessionID()
				podName := fmt.Sprintf("factorio-session-%s", sessionID)
				b := buildInfos[buildID]
				buildStr := b.game + ":" + b.version
				name := fmt.Sprintf("%s-%s-%s", workspaceName, saveName, buildStr)
				saveID := saveIDs[saveName]

				if _, err := db.ExecContext(r.Context(),
					`INSERT INTO sessions (id, name, pod_name, workspace_id, save_id, run_id, build_id, status) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
					sessionID, name, podName, workspaceID, saveID, runID, buildID, StatusPending,
				); err != nil {
					http.Error(w, fmt.Sprintf("failed to record session: %v", err), http.StatusInternalServerError)
					return
				}
				entries = append(entries, entry{id: sessionID, saveName: saveName, build: buildStr, image: b.image, podName: podName})
			}
		}

		for _, e := range entries {
			e := e
			launchPipeline(func() {
				runSessionPipeline(client, gatewayURL, savesBucket, db, e.id, e.podName, e.saveName, e.image, userID, workspaceID)
			})
		}

		resp := createRunResponse{ID: runID}
		for _, e := range entries {
			resp.Sessions = append(resp.Sessions, runSessionSummary{
				ID:       e.id,
				SaveName: e.saveName,
				Build:    e.build,
				Status:   StatusPending,
			})
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		json.NewEncoder(w).Encode(resp)
	}
}

type runListItem struct {
	ID       string              `json:"id"`
	Saves    []string            `json:"saves"`
	Builds   []buildEntry        `json:"builds"`
	Sessions []runSessionSummary `json:"sessions"`
}

func ListRuns(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		workspaceID := r.PathValue("id")
		userID, _ := UserIDFromContext(r.Context())

		var exists bool
		if err := db.QueryRowContext(r.Context(),
			`SELECT EXISTS(SELECT 1 FROM workspaces WHERE id = $1 AND user_id = $2)`,
			workspaceID, userID,
		).Scan(&exists); err != nil {
			http.Error(w, fmt.Sprintf("failed to look up workspace: %v", err), http.StatusInternalServerError)
			return
		}
		if !exists {
			http.Error(w, "workspace not found", http.StatusNotFound)
			return
		}

		rows, err := db.QueryContext(r.Context(),
			`SELECT r.id, r.saves,
			        s.id, sv.name, s.status, s.gateway_port,
			        b.id, b.game, b.version, b.image, b.created_at
			 FROM runs r
			 LEFT JOIN sessions s ON s.run_id = r.id
			 LEFT JOIN saves sv ON sv.id = s.save_id
			 LEFT JOIN builds b ON b.id = s.build_id
			 WHERE r.workspace_id = $1
			 ORDER BY r.created_at DESC, s.id`,
			workspaceID,
		)
		if err != nil {
			http.Error(w, fmt.Sprintf("failed to list runs: %v", err), http.StatusInternalServerError)
			return
		}
		defer rows.Close()

		runsMap := map[string]*runListItem{}
		buildsSeenPerRun := map[string]map[string]struct{}{}
		var order []string
		for rows.Next() {
			var runID string
			var savesJSON []byte
			var sessionID, saveName, sessionStatus, sessionPort sql.NullString
			var buildID, buildGame, buildVersion, buildImage sql.NullString
			var buildCreatedAt sql.NullTime
			if err := rows.Scan(
				&runID, &savesJSON,
				&sessionID, &saveName, &sessionStatus, &sessionPort,
				&buildID, &buildGame, &buildVersion, &buildImage, &buildCreatedAt,
			); err != nil {
				http.Error(w, fmt.Sprintf("failed to scan run: %v", err), http.StatusInternalServerError)
				return
			}
			if _, seen := runsMap[runID]; !seen {
				var saves []string
				json.Unmarshal(savesJSON, &saves)
				runsMap[runID] = &runListItem{ID: runID, Saves: saves}
				buildsSeenPerRun[runID] = map[string]struct{}{}
				order = append(order, runID)
			}
			if sessionID.Valid {
				runsMap[runID].Sessions = append(runsMap[runID].Sessions, runSessionSummary{
					ID:          sessionID.String,
					SaveName:    saveName.String,
					Build:       buildGame.String + ":" + buildVersion.String,
					Status:      sessionStatus.String,
					GatewayPort: sessionPort.String,
				})
				if _, seen := buildsSeenPerRun[runID][buildID.String]; !seen {
					buildsSeenPerRun[runID][buildID.String] = struct{}{}
					runsMap[runID].Builds = append(runsMap[runID].Builds, buildEntry{
						ID:        buildID.String,
						Game:      buildGame.String,
						Version:   buildVersion.String,
						Image:     buildImage.String,
						CreatedAt: buildCreatedAt.Time,
					})
				}
			}
		}

		result := make([]runListItem, 0, len(order))
		for _, id := range order {
			result = append(result, *runsMap[id])
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(result)
	}
}

func DeleteRun(client kubernetes.Interface, gatewayURL string, db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		workspaceID := r.PathValue("id")
		runID := r.PathValue("run_id")
		userID, _ := UserIDFromContext(r.Context())

		var exists bool
		if err := db.QueryRowContext(r.Context(),
			`SELECT EXISTS(
			   SELECT 1 FROM runs r
			   JOIN workspaces w ON w.id = r.workspace_id
			   WHERE r.id = $1 AND w.id = $2 AND w.user_id = $3
			 )`,
			runID, workspaceID, userID,
		).Scan(&exists); err != nil {
			http.Error(w, fmt.Sprintf("failed to look up run: %v", err), http.StatusInternalServerError)
			return
		}
		if !exists {
			http.Error(w, "run not found", http.StatusNotFound)
			return
		}

		rows, err := db.QueryContext(r.Context(),
			`SELECT id, pod_name, gateway_port FROM sessions WHERE run_id = $1`,
			runID,
		)
		if err != nil {
			http.Error(w, fmt.Sprintf("failed to list sessions: %v", err), http.StatusInternalServerError)
			return
		}

		type sessionInfo struct {
			id          string
			podName     string
			gatewayPort sql.NullInt32
		}
		var sessions []sessionInfo
		for rows.Next() {
			var s sessionInfo
			if err := rows.Scan(&s.id, &s.podName, &s.gatewayPort); err != nil {
				http.Error(w, fmt.Sprintf("failed to scan session: %v", err), http.StatusInternalServerError)
				return
			}
			sessions = append(sessions, s)
		}
		rows.Close()

		for _, s := range sessions {
			if s.gatewayPort.Valid {
				releaseFromGateway(r.Context(), gatewayURL, int(s.gatewayPort.Int32))
			}
			if err := client.CoreV1().Pods(namespace).Delete(r.Context(), s.podName, metav1.DeleteOptions{}); err != nil {
				slog.Warn("failed to delete pod during run teardown", "pod", s.podName, "error", err)
			}
		}

		db.ExecContext(r.Context(), `DELETE FROM runs WHERE id = $1`, runID)

		slog.Info("run deleted", "run_id", runID, "sessions", len(sessions))
		w.WriteHeader(http.StatusNoContent)
	}
}
