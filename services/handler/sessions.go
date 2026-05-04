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

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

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
	PodName   string `json:"pod_name"`
	Namespace string `json:"namespace"`
	Port      int    `json:"port"`
}

func CreateSession(client kubernetes.Interface, gatewayURL, savesBucket string, db *sql.DB) http.HandlerFunc {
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

		var req createSessionRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid request body", http.StatusBadRequest)
			return
		}
		if req.Name == "" {
			http.Error(w, "name is required", http.StatusBadRequest)
			return
		}
		if req.SaveName == "" {
			http.Error(w, "save_name is required", http.StatusBadRequest)
			return
		}

		podName := fmt.Sprintf("factorio-session-%s", req.Name)
		pod := buildPod(podName, namespace, req.SaveName, savesBucket, userID, workspaceID)

		start := time.Now()

		if _, err := client.CoreV1().Pods(namespace).Create(r.Context(), pod, metav1.CreateOptions{}); err != nil {
			http.Error(w, fmt.Sprintf("failed to create pod: %v", err), http.StatusInternalServerError)
			return
		}
		createPodMs := observeStep("create_pod", start)

		ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		defer cancel()

		t := time.Now()
		podIP, podTimings, err := waitForPodIP(ctx, client, namespace, podName)
		if err != nil {
			client.CoreV1().Pods(namespace).Delete(context.Background(), podName, metav1.DeleteOptions{})
			http.Error(w, fmt.Sprintf("pod did not get an IP: %v", err), http.StatusInternalServerError)
			return
		}
		waitForReadyMs := observeStep("wait_for_ready", t)

		t = time.Now()
		port, err := registerWithGateway(ctx, gatewayURL, podIP, podPort)
		if err != nil {
			client.CoreV1().Pods(namespace).Delete(context.Background(), podName, metav1.DeleteOptions{})
			http.Error(w, fmt.Sprintf("failed to register with gateway: %v", err), http.StatusInternalServerError)
			return
		}
		registerGatewayMs := observeStep("register_with_gateway", t)

		totalMs := observeStep("total", start)

		if _, err := db.ExecContext(r.Context(),
			`INSERT INTO sessions (pod_name, gateway_port, workspace_id) VALUES ($1, $2, $3)`, podName, port, workspaceID,
		); err != nil {
			http.Error(w, fmt.Sprintf("failed to record session: %v", err), http.StatusInternalServerError)
			return
		}

		slog.Info("session created",
			"session", req.Name,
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

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(createSessionResponse{
			PodName:   podName,
			Namespace: namespace,
			Port:      port,
		})
	}
}

func DeleteSession(client kubernetes.Interface, gatewayURL string, db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		workspaceID := r.PathValue("id")
		userID, _ := UserIDFromContext(r.Context())
		podName := fmt.Sprintf("factorio-session-%s", r.PathValue("name"))

		var gatewayPort int
		db.QueryRowContext(r.Context(),
			`SELECT s.gateway_port FROM sessions s
			 JOIN workspaces w ON w.id = s.workspace_id
			 WHERE s.pod_name = $1 AND w.id = $2 AND w.user_id = $3`,
			podName, workspaceID, userID,
		).Scan(&gatewayPort)
		if gatewayPort != 0 {
			releaseFromGateway(r.Context(), gatewayURL, gatewayPort)
		}

		if err := client.CoreV1().Pods(namespace).Delete(r.Context(), podName, metav1.DeleteOptions{}); err != nil {
			http.Error(w, fmt.Sprintf("failed to delete pod: %v", err), http.StatusInternalServerError)
			return
		}

		db.ExecContext(r.Context(), `DELETE FROM sessions WHERE pod_name = $1`, podName)

		slog.Info("session deleted", "pod", podName, "gateway_port", gatewayPort)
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
