package handler

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/yunseong/insta-factorio/services/metrics"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

const (
	namespace             = "factorio-sessions"
	podPort               = 34197
	gatewayPortAnnotation = "insta-factorio/gateway-port"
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
		pod := buildPod(podName, namespace, req.SaveName, savesBucket)

		start := time.Now()

		t := time.Now()
		if _, err := client.CoreV1().Pods(namespace).Create(r.Context(), pod, metav1.CreateOptions{}); err != nil {
			http.Error(w, fmt.Sprintf("failed to create pod: %v", err), http.StatusInternalServerError)
			return
		}
		createPodMs := time.Since(t).Milliseconds()
		metrics.CreateSessionDuration.WithLabelValues("create_pod").Observe(time.Since(t).Seconds())

		ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		defer cancel()

		t = time.Now()
		podIP, podTimings, err := waitForPodIP(ctx, client, namespace, podName)
		if err != nil {
			client.CoreV1().Pods(namespace).Delete(context.Background(), podName, metav1.DeleteOptions{})
			http.Error(w, fmt.Sprintf("pod did not get an IP: %v", err), http.StatusInternalServerError)
			return
		}
		waitForPodIPMs := time.Since(t).Milliseconds()
		metrics.CreateSessionDuration.WithLabelValues("wait_for_pod_ip").Observe(time.Since(t).Seconds())

		t = time.Now()
		port, err := registerWithGateway(ctx, gatewayURL, podIP, podPort)
		if err != nil {
			client.CoreV1().Pods(namespace).Delete(context.Background(), podName, metav1.DeleteOptions{})
			http.Error(w, fmt.Sprintf("failed to register with gateway: %v", err), http.StatusInternalServerError)
			return
		}
		registerGatewayMs := time.Since(t).Milliseconds()
		metrics.CreateSessionDuration.WithLabelValues("register_with_gateway").Observe(time.Since(t).Seconds())

		t = time.Now()
		if err := annotatePodPort(ctx, client, namespace, podName, port); err != nil {
			client.CoreV1().Pods(namespace).Delete(context.Background(), podName, metav1.DeleteOptions{})
			http.Error(w, fmt.Sprintf("failed to annotate pod: %v", err), http.StatusInternalServerError)
			return
		}
		annotatePodMs := time.Since(t).Milliseconds()
		metrics.CreateSessionDuration.WithLabelValues("annotate_pod").Observe(time.Since(t).Seconds())

		totalMs := time.Since(start).Milliseconds()
		metrics.CreateSessionDuration.WithLabelValues("total").Observe(time.Since(start).Seconds())

		if _, err := db.ExecContext(r.Context(),
			`INSERT INTO sessions (pod_name) VALUES ($1)`, podName,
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
			"wait_for_pod_ip_ms", waitForPodIPMs,
			"pod_scheduled_ms", podTimings.scheduledMs,
			"pod_network_ready_ms", podTimings.networkReadyMs,
			"init_container_ms", podTimings.initContainerMs,
			"container_start_ms", podTimings.containerStartMs,
			"readiness_ms", podTimings.readinessMs,
			"register_gateway_ms", registerGatewayMs,
			"annotate_pod_ms", annotatePodMs,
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
		podName := fmt.Sprintf("factorio-session-%s", r.PathValue("name"))

		pod, err := client.CoreV1().Pods(namespace).Get(r.Context(), podName, metav1.GetOptions{})
		if err != nil {
			http.Error(w, fmt.Sprintf("failed to get pod: %v", err), http.StatusInternalServerError)
			return
		}

		if portStr, ok := pod.Annotations[gatewayPortAnnotation]; ok {
			port, err := strconv.Atoi(portStr)
			if err == nil {
				releaseFromGateway(r.Context(), gatewayURL, port)
			}
		}

		if err := client.CoreV1().Pods(namespace).Delete(r.Context(), podName, metav1.DeleteOptions{}); err != nil {
			http.Error(w, fmt.Sprintf("failed to delete pod: %v", err), http.StatusInternalServerError)
			return
		}

		db.ExecContext(r.Context(), `DELETE FROM sessions WHERE pod_name = $1`, podName)

		w.WriteHeader(http.StatusNoContent)
	}
}

type podTimings struct {
	scheduledMs      int64
	initContainerMs  int64
	containerStartMs int64
	readinessMs      int64
	networkReadyMs   int64
}

func waitForPodIP(ctx context.Context, client kubernetes.Interface, namespace, name string) (string, podTimings, error) {
	watcher, err := client.CoreV1().Pods(namespace).Watch(ctx, metav1.ListOptions{
		FieldSelector: fmt.Sprintf("metadata.name=%s", name),
	})
	if err != nil {
		return "", podTimings{}, err
	}
	defer watcher.Stop()

	var scheduledAt *time.Time
	var initFinishedAt *time.Time
	var containerStartedAt *time.Time
	var containersReadyAt *time.Time
	var timings podTimings

	for {
		select {
		case <-ctx.Done():
			return "", podTimings{}, ctx.Err()
		case event, ok := <-watcher.ResultChan():
			if !ok {
				return "", podTimings{}, fmt.Errorf("watch channel closed")
			}
			pod, ok := event.Object.(*corev1.Pod)
			if !ok {
				continue
			}

			for _, c := range pod.Status.Conditions {
				if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionTrue && scheduledAt == nil {
					t := c.LastTransitionTime.Time
					scheduledAt = &t
					timings.scheduledMs = t.Sub(pod.CreationTimestamp.Time).Milliseconds()
					metrics.CreateSessionDuration.WithLabelValues("pod_scheduled").Observe(t.Sub(pod.CreationTimestamp.Time).Seconds())
				}
				if c.Type == corev1.ContainersReady && c.Status == corev1.ConditionTrue && containersReadyAt == nil && scheduledAt != nil {
					t := c.LastTransitionTime.Time
					containersReadyAt = &t
					timings.networkReadyMs = t.Sub(*scheduledAt).Milliseconds()
					metrics.CreateSessionDuration.WithLabelValues("pod_network_ready").Observe(t.Sub(*scheduledAt).Seconds())
				}
			}

			if scheduledAt != nil && initFinishedAt == nil && len(pod.Status.InitContainerStatuses) > 0 {
				if s := pod.Status.InitContainerStatuses[0]; s.State.Terminated != nil {
					t := s.State.Terminated.FinishedAt.Time
					initFinishedAt = &t
					timings.initContainerMs = t.Sub(*scheduledAt).Milliseconds()
					metrics.CreateSessionDuration.WithLabelValues("init_container").Observe(t.Sub(*scheduledAt).Seconds())
				}
			}

			if initFinishedAt != nil && containerStartedAt == nil && len(pod.Status.ContainerStatuses) > 0 {
				if s := pod.Status.ContainerStatuses[0]; s.State.Running != nil {
					t := s.State.Running.StartedAt.Time
					containerStartedAt = &t
					timings.containerStartMs = t.Sub(*initFinishedAt).Milliseconds()
					metrics.CreateSessionDuration.WithLabelValues("container_start").Observe(t.Sub(*initFinishedAt).Seconds())
				}
			}

			// compute readiness after both containersReadyAt and containerStartedAt are known
			if containersReadyAt != nil && containerStartedAt != nil && timings.readinessMs == 0 {
				timings.readinessMs = containersReadyAt.Sub(*containerStartedAt).Milliseconds()
				metrics.CreateSessionDuration.WithLabelValues("readiness").Observe(containersReadyAt.Sub(*containerStartedAt).Seconds())
			}

			if pod.Status.PodIP != "" && isPodReady(pod) {
				return pod.Status.PodIP, timings, nil
			}
		}
	}
}

func isPodReady(pod *corev1.Pod) bool {
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.ContainersReady && c.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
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

func annotatePodPort(ctx context.Context, client kubernetes.Interface, namespace, podName string, port int) error {
	pod, err := client.CoreV1().Pods(namespace).Get(ctx, podName, metav1.GetOptions{})
	if err != nil {
		return err
	}
	if pod.Annotations == nil {
		pod.Annotations = make(map[string]string)
	}
	pod.Annotations[gatewayPortAnnotation] = strconv.Itoa(port)
	_, err = client.CoreV1().Pods(namespace).Update(ctx, pod, metav1.UpdateOptions{})
	return err
}

func buildPod(name, namespace, saveName, savesBucket string) *corev1.Pod {
	gracePeriod := int64(120)
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
		},
		Spec: corev1.PodSpec{
			RestartPolicy:                 corev1.RestartPolicyNever,
			TerminationGracePeriodSeconds: &gracePeriod,
			InitContainers: []corev1.Container{
				{
					Name:  "fetch-save",
					Image: "amazon/aws-cli:latest",
					Command: []string{
						"aws", "s3", "cp",
						fmt.Sprintf("s3://%s/%s.zip", savesBucket, saveName),
						"/factorio/saves/save.zip",
					},
					VolumeMounts: []corev1.VolumeMount{
						{Name: "saves", MountPath: "/factorio/saves"},
					},
				},
			},
			Containers: []corev1.Container{
				{
					Name:    "factorio",
					Image:   "ACCOUNT_ID.dkr.ecr.us-west-2.amazonaws.com/insta-factorio/factorio:latest",
					Command: []string{"/factorio-session-wrapper"},
					Env: []corev1.EnvVar{
						{Name: "SAVES_BUCKET", Value: savesBucket},
						{Name: "SAVE_NAME", Value: saveName},
						{Name: "AWS_REGION", Value: "us-west-2"},
					},
					VolumeMounts: []corev1.VolumeMount{
						{Name: "saves", MountPath: "/factorio/saves"},
					},
					ReadinessProbe: &corev1.Probe{
						ProbeHandler: corev1.ProbeHandler{
							Exec: &corev1.ExecAction{
								Command: []string{"sh", "-c", "grep -qi 8595 /proc/net/udp"},
							},
						},
						InitialDelaySeconds: 1,
						PeriodSeconds:       1,
					},
				},
			},
			Volumes: []corev1.Volume{
				{
					Name:         "saves",
					VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
				},
			},
		},
	}
}

func generatePassword() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
