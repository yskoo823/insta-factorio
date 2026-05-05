package handler

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

var newSessionID = uuid.NewString

var launchPipeline = func(fn func()) { go fn() }

const (
	namespace              = "factorio-sessions"
	podPort                = 34197
	readinessGateCondition = "insta-factorio.io/server-bound"
	sessionServiceAccount  = "factorio-session"
)

type createSessionRequest struct {
	Name     string `json:"name"`
	SaveName string `json:"save_name"`
}

type createSessionResponse struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

func CreateSession(client kubernetes.Interface, gatewayURL, savesBucket string, db *sql.DB) http.HandlerFunc {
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

		var req createSessionRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid request body", http.StatusBadRequest)
			return
		}
		if req.SaveName == "" {
			http.Error(w, "save_name is required", http.StatusBadRequest)
			return
		}
		if req.Name == "" {
			req.Name = workspaceName + "-" + req.SaveName
		}

		var saveID string
		err = db.QueryRowContext(r.Context(),
			`SELECT id FROM saves WHERE workspace_id = $1 AND name = $2`,
			workspaceID, req.SaveName,
		).Scan(&saveID)
		if err == sql.ErrNoRows {
			http.Error(w, "save not found", http.StatusNotFound)
			return
		}
		if err != nil {
			http.Error(w, fmt.Sprintf("failed to look up save: %v", err), http.StatusInternalServerError)
			return
		}

		var sessionExists bool
		db.QueryRowContext(r.Context(),
			`SELECT EXISTS(SELECT 1 FROM sessions WHERE workspace_id = $1 AND save_id = $2)`,
			workspaceID, saveID,
		).Scan(&sessionExists)
		if sessionExists {
			http.Error(w, "session already exists for this save", http.StatusConflict)
			return
		}

		sessionID := newSessionID()
		podName := fmt.Sprintf("factorio-session-%s", sessionID)

		if _, err := db.ExecContext(r.Context(),
			`INSERT INTO sessions (id, name, pod_name, workspace_id, save_id, status) VALUES ($1, $2, $3, $4, $5, $6)`,
			sessionID, req.Name, podName, workspaceID, saveID, StatusPending,
		); err != nil {
			http.Error(w, fmt.Sprintf("failed to record session: %v", err), http.StatusInternalServerError)
			return
		}

		launchPipeline(func() {
			runSessionPipeline(client, gatewayURL, savesBucket, db, sessionID, podName, req.SaveName, userID, workspaceID)
		})

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		json.NewEncoder(w).Encode(createSessionResponse{
			ID:     sessionID,
			Name:   req.Name,
			Status: StatusPending,
		})
	}
}

func runSessionPipeline(client kubernetes.Interface, gatewayURL, savesBucket string, db *sql.DB, sessionID, podName, saveName, userID, workspaceID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	updateStatus(ctx, db, sessionID, StatusCreating, "")

	pod := buildPod(podName, namespace, saveName, savesBucket, userID, workspaceID)

	start := time.Now()
	if _, err := client.CoreV1().Pods(namespace).Create(ctx, pod, metav1.CreateOptions{}); err != nil {
		failSession(ctx, db, sessionID, fmt.Sprintf("failed to create pod: %v", err))
		return
	}
	createPodMs := observeStep("create_pod", start)

	var port int
	var registerGatewayMs int64

	cleanup := func() {
		client.CoreV1().Pods(namespace).Delete(context.Background(), podName, metav1.DeleteOptions{})
		if port != 0 {
			releaseFromGateway(context.Background(), gatewayURL, port)
		}
	}

	t := time.Now()
	podTimings, err := watchPodToReady(ctx, client, namespace, podName, t, func(podIP string) error {
		rt := time.Now()
		p, err := registerWithGateway(ctx, gatewayURL, podIP, podPort)
		if err != nil {
			return fmt.Errorf("failed to register with gateway: %w", err)
		}
		port = p
		registerGatewayMs = observeStep("register_with_gateway", rt)

		if _, err := db.ExecContext(ctx,
			`UPDATE sessions SET status = $1, gateway_port = $2 WHERE id = $3`,
			StatusStarting, port, sessionID,
		); err != nil {
			return fmt.Errorf("failed to record gateway port: %w", err)
		}
		sessionEvents.Publish(sessionID, sessionEvent{Status: StatusStarting, Port: &port})
		return nil
	})
	waitForReadyMs := observeStep("wait_for_ready", t)
	if err != nil {
		cleanup()
		failSession(ctx, db, sessionID, err.Error())
		return
	}

	totalMs := observeStep("total", start)

	if _, err := db.ExecContext(ctx,
		`UPDATE sessions SET status = $1 WHERE id = $2`,
		StatusReady, sessionID,
	); err != nil {
		cleanup()
		failSession(ctx, db, sessionID, fmt.Sprintf("failed to mark ready: %v", err))
		return
	}
	sessionEvents.Publish(sessionID, sessionEvent{Status: StatusReady, Port: &port})

	slog.Info("session created",
		"session_id", sessionID,
		"pod", podName,
		"port", port,
		"total_ms", totalMs,
		"create_pod_ms", createPodMs,
		"wait_for_ready_ms", waitForReadyMs,
		"pod_scheduled_ms", podTimings.scheduledMs,
		"container_start_ms", podTimings.containerStartMs,
		"readiness_ms", podTimings.readinessMs,
		"register_gateway_ms", registerGatewayMs,
	)
}

func updateStatus(ctx context.Context, db *sql.DB, sessionID, status, errMsg string) {
	if _, err := db.ExecContext(ctx,
		`UPDATE sessions SET status = $1, error = $2 WHERE id = $3`,
		status, sql.NullString{String: errMsg, Valid: errMsg != ""}, sessionID,
	); err != nil {
		slog.Error("failed to update session status", "session_id", sessionID, "status", status, "error", err)
	}
	sessionEvents.Publish(sessionID, sessionEvent{Status: status, Error: errMsg})
}

func failSession(ctx context.Context, db *sql.DB, sessionID, errMsg string) {
	slog.Error("session pipeline failed", "session_id", sessionID, "error", errMsg)
	updateStatus(ctx, db, sessionID, StatusFailed, errMsg)
}

func DeleteSession(client kubernetes.Interface, gatewayURL string, db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		workspaceID := r.PathValue("id")
		sessionID := r.PathValue("session_id")
		userID, _ := UserIDFromContext(r.Context())

		var podName string
		var gatewayPort sql.NullInt32
		err := db.QueryRowContext(r.Context(),
			`SELECT s.pod_name, s.gateway_port FROM sessions s
			 JOIN workspaces w ON w.id = s.workspace_id
			 WHERE s.id = $1 AND w.id = $2 AND w.user_id = $3`,
			sessionID, workspaceID, userID,
		).Scan(&podName, &gatewayPort)
		if err == sql.ErrNoRows {
			http.Error(w, "session not found", http.StatusNotFound)
			return
		}
		if err != nil {
			http.Error(w, fmt.Sprintf("failed to look up session: %v", err), http.StatusInternalServerError)
			return
		}

		if gatewayPort.Valid {
			releaseFromGateway(r.Context(), gatewayURL, int(gatewayPort.Int32))
		}

		if err := client.CoreV1().Pods(namespace).Delete(r.Context(), podName, metav1.DeleteOptions{}); err != nil {
			http.Error(w, fmt.Sprintf("failed to delete pod: %v", err), http.StatusInternalServerError)
			return
		}

		db.ExecContext(r.Context(), `DELETE FROM sessions WHERE id = $1`, sessionID)

		slog.Info("session deleted", "session_id", sessionID, "pod", podName, "gateway_port", gatewayPort.Int32)
		w.WriteHeader(http.StatusNoContent)
	}
}

func registerWithGateway(ctx context.Context, gatewayURL, podIP string, podPort int) (int, error) {
	body, _ := json.Marshal(map[string]any{
		"pod_ip":   podIP,
		"pod_port": podPort,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, gatewayURL+"/mappings", bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusCreated {
		return 0, fmt.Errorf("gateway returned %d", resp.StatusCode)
	}

	var result struct {
		Port int `json:"port"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return 0, err
	}
	return result.Port, nil
}

func releaseFromGateway(ctx context.Context, gatewayURL string, port int) {
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, fmt.Sprintf("%s/mappings/%d", gatewayURL, port), nil)
	if err != nil {
		return
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return
	}
	resp.Body.Close()
}

func buildPod(name, namespace, saveName, savesBucket, userID, workspaceID string) *corev1.Pod {
	gracePeriod := int64(120)
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
		},
		Spec: corev1.PodSpec{
			RestartPolicy:                 corev1.RestartPolicyNever,
			TerminationGracePeriodSeconds: &gracePeriod,
			ServiceAccountName:            sessionServiceAccount,
			NodeSelector:                  map[string]string{"role": "sessions"},
			ReadinessGates: []corev1.PodReadinessGate{
				{ConditionType: readinessGateCondition},
			},
			Containers: []corev1.Container{
				{
					Name:            "factorio",
					Image:           "ACCOUNT_ID.dkr.ecr.us-west-2.amazonaws.com/insta-factorio/factorio:latest",
					ImagePullPolicy: corev1.PullIfNotPresent,
					Command:         []string{"/factorio-session-wrapper"},
					Env: []corev1.EnvVar{
						{Name: "SAVES_BUCKET", Value: savesBucket},
						{Name: "USER_ID", Value: userID},
						{Name: "WORKSPACE_ID", Value: workspaceID},
						{Name: "SAVE_NAME", Value: saveName},
						{Name: "AWS_REGION", Value: "us-west-2"},
						{Name: "POD_NAME", ValueFrom: &corev1.EnvVarSource{
							FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.name"},
						}},
						{Name: "POD_NAMESPACE", ValueFrom: &corev1.EnvVarSource{
							FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.namespace"},
						}},
					},
				},
			},
		},
	}
}
