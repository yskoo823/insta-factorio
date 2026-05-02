package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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
	Name string `json:"name"`
}

type createSessionResponse struct {
	PodName   string `json:"pod_name"`
	Namespace string `json:"namespace"`
	Port      int    `json:"port"`
}

func CreateSession(client *kubernetes.Clientset, gatewayURL string) http.HandlerFunc {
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

		podName := fmt.Sprintf("factorio-session-%s", req.Name)
		pod := buildPod(podName, namespace)

		start := time.Now()
		t := time.Now()
		if _, err := client.CoreV1().Pods(namespace).Create(r.Context(), pod, metav1.CreateOptions{}); err != nil {
			http.Error(w, fmt.Sprintf("failed to create pod: %v", err), http.StatusInternalServerError)
			return
		}
		metrics.CreateSessionDuration.WithLabelValues("create_pod").Observe(time.Since(t).Seconds())

		ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		defer cancel()

		t = time.Now()
		podIP, err := waitForPodIP(ctx, client, namespace, podName)
		if err != nil {
			client.CoreV1().Pods(namespace).Delete(context.Background(), podName, metav1.DeleteOptions{})
			http.Error(w, fmt.Sprintf("pod did not get an IP: %v", err), http.StatusInternalServerError)
			return
		}
		metrics.CreateSessionDuration.WithLabelValues("wait_for_pod_ip").Observe(time.Since(t).Seconds())

		t = time.Now()
		port, err := registerWithGateway(ctx, gatewayURL, podIP, podPort)
		if err != nil {
			client.CoreV1().Pods(namespace).Delete(context.Background(), podName, metav1.DeleteOptions{})
			http.Error(w, fmt.Sprintf("failed to register with gateway: %v", err), http.StatusInternalServerError)
			return
		}
		metrics.CreateSessionDuration.WithLabelValues("register_with_gateway").Observe(time.Since(t).Seconds())

		t = time.Now()
		if err := annotatePodPort(ctx, client, namespace, podName, port); err != nil {
			client.CoreV1().Pods(namespace).Delete(context.Background(), podName, metav1.DeleteOptions{})
			http.Error(w, fmt.Sprintf("failed to annotate pod: %v", err), http.StatusInternalServerError)
			return
		}
		metrics.CreateSessionDuration.WithLabelValues("annotate_pod").Observe(time.Since(t).Seconds())
		metrics.CreateSessionDuration.WithLabelValues("total").Observe(time.Since(start).Seconds())

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(createSessionResponse{
			PodName:   podName,
			Namespace: namespace,
			Port:      port,
		})
	}
}

func DeleteSession(client *kubernetes.Clientset, gatewayURL string) http.HandlerFunc {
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

		w.WriteHeader(http.StatusNoContent)
	}
}

func waitForPodIP(ctx context.Context, client *kubernetes.Clientset, namespace, name string) (string, error) {
	watcher, err := client.CoreV1().Pods(namespace).Watch(ctx, metav1.ListOptions{
		FieldSelector: fmt.Sprintf("metadata.name=%s", name),
	})
	if err != nil {
		return "", err
	}
	defer watcher.Stop()

	var scheduledAt *time.Time

	for {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case event, ok := <-watcher.ResultChan():
			if !ok {
				return "", fmt.Errorf("watch channel closed")
			}
			pod, ok := event.Object.(*corev1.Pod)
			if !ok {
				continue
			}

			for _, c := range pod.Status.Conditions {
				if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionTrue && scheduledAt == nil {
					t := c.LastTransitionTime.Time
					scheduledAt = &t
					metrics.CreateSessionDuration.WithLabelValues("pod_scheduled").Observe(t.Sub(pod.CreationTimestamp.Time).Seconds())
				}
				if c.Type == corev1.ContainersReady && c.Status == corev1.ConditionTrue && scheduledAt != nil {
					metrics.CreateSessionDuration.WithLabelValues("pod_network_ready").Observe(c.LastTransitionTime.Time.Sub(*scheduledAt).Seconds())
				}
			}

			if pod.Status.PodIP != "" && isPodReady(pod) {
				return pod.Status.PodIP, nil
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

func annotatePodPort(ctx context.Context, client *kubernetes.Clientset, namespace, podName string, port int) error {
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

func buildPod(name, namespace string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
		},
		Spec: corev1.PodSpec{
			RestartPolicy: corev1.RestartPolicyNever,
			Containers: []corev1.Container{
				{
					Name:  "factorio",
					Image: "ACCOUNT_ID.dkr.ecr.us-west-2.amazonaws.com/insta-factorio/factorio:latest",
				},
			},
		},
	}
}
