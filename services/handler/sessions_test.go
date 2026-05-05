package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/prometheus/client_golang/prometheus"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestCreateSession(t *testing.T) {
	const testWorkspaceID = "workspace-123"
	const testUserID = "user-123"
	const testSaveID = "save-123"
	const fixedSessionID = "11111111-1111-1111-1111-111111111111"

	origNewSessionID := newSessionID
	newSessionID = func() string { return fixedSessionID }
	t.Cleanup(func() { newSessionID = origNewSessionID })

	origLaunchPipeline := launchPipeline
	launchPipeline = func(fn func()) { fn() }
	t.Cleanup(func() { launchPipeline = origLaunchPipeline })

	// Capture slog output
	var logBuf bytes.Buffer
	orig := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logBuf, nil)))
	t.Cleanup(func() { slog.SetDefault(orig) })

	// Record metric counts before
	metricsBefore := gatherHistogramCounts(t)

	fakeClient := fake.NewSimpleClientset()

	watcher := watch.NewFake()
	fakeClient.PrependWatchReactor("pods", k8stesting.DefaultWatchReactor(watcher, nil))

	var gatewayReq struct {
		PodIP   string `json:"pod_ip"`
		PodPort int    `json:"pod_port"`
	}
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&gatewayReq)
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]int{"port": 30000})
	}))
	defer gateway.Close()

	go func() {
		time.Sleep(10 * time.Millisecond)
		now := metav1.Now()
		watcher.Modify(&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "factorio-session-" + fixedSessionID,
				Namespace:         namespace,
				CreationTimestamp: metav1.Now(),
			},
			Status: corev1.PodStatus{
				PodIP: "10.0.0.1",
				ContainerStatuses: []corev1.ContainerStatus{
					{
						State: corev1.ContainerState{
							Running: &corev1.ContainerStateRunning{
								StartedAt: now,
							},
						},
					},
				},
				Conditions: []corev1.PodCondition{
					{
						Type:               corev1.PodScheduled,
						Status:             corev1.ConditionTrue,
						LastTransitionTime: now,
					},
					{
						Type:               corev1.PodConditionType(readinessGateCondition),
						Status:             corev1.ConditionTrue,
						LastTransitionTime: now,
					},
				},
			},
		})
	}()

	body, _ := json.Marshal(map[string]string{
		"name":      "my-session",
		"save_name": "test_world",
	})
	req := httptest.NewRequest(http.MethodPost, "/workspaces/"+testWorkspaceID+"/sessions", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("id", testWorkspaceID)
	req = req.WithContext(WithUserID(context.Background(), testUserID))
	w := httptest.NewRecorder()

	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("failed to create sqlmock: %v", err)
	}
	defer db.Close()
	mock.ExpectQuery("SELECT name FROM workspaces").
		WithArgs(testWorkspaceID, testUserID).
		WillReturnRows(sqlmock.NewRows([]string{"name"}).AddRow("my-workspace"))
	mock.ExpectQuery("SELECT id FROM saves").
		WithArgs(testWorkspaceID, "test_world").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(testSaveID))
	mock.ExpectQuery("SELECT EXISTS").
		WithArgs(testWorkspaceID, testSaveID).
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
	mock.ExpectExec("INSERT INTO sessions").
		WithArgs(fixedSessionID, "my-session", "factorio-session-"+fixedSessionID, testWorkspaceID, testSaveID, StatusPending).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectExec("UPDATE sessions").
		WithArgs(StatusCreating, sqlmock.AnyArg(), fixedSessionID).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE sessions").
		WithArgs(StatusRegistering, sqlmock.AnyArg(), fixedSessionID).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE sessions").
		WithArgs(StatusReady, 30000, fixedSessionID).
		WillReturnResult(sqlmock.NewResult(0, 1))

	CreateSession(fakeClient, gateway.URL, "test-bucket", db)(w, req)

	if w.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d: %s", w.Code, w.Body.String())
	}

	// Verify pod was created with expected values
	actions := fakeClient.Actions()
	var createAction k8stesting.CreateAction
	for _, a := range actions {
		if a.GetVerb() == "create" {
			createAction = a.(k8stesting.CreateAction)
			break
		}
	}
	if createAction == nil {
		t.Fatal("expected pod create action")
	}
	pod := createAction.GetObject().(*corev1.Pod)
	if pod.Namespace != namespace {
		t.Errorf("expected namespace %q, got %q", namespace, pod.Namespace)
	}
	if pod.Name != "factorio-session-" + fixedSessionID {
		t.Errorf("expected pod name %q, got %q", "factorio-session-" + fixedSessionID, pod.Name)
	}
	if pod.Spec.ServiceAccountName != sessionServiceAccount {
		t.Errorf("expected service account %q, got %q", sessionServiceAccount, pod.Spec.ServiceAccountName)
	}
	if len(pod.Spec.ReadinessGates) != 1 || string(pod.Spec.ReadinessGates[0].ConditionType) != readinessGateCondition {
		t.Errorf("expected readiness gate %q, got %+v", readinessGateCondition, pod.Spec.ReadinessGates)
	}
	envNames := map[string]bool{}
	for _, e := range pod.Spec.Containers[0].Env {
		envNames[e.Name] = true
	}
	for _, name := range []string{"POD_NAME", "POD_NAMESPACE", "SAVES_BUCKET", "USER_ID", "WORKSPACE_ID", "SAVE_NAME"} {
		if !envNames[name] {
			t.Errorf("expected container env %q", name)
		}
	}

	// Verify gateway was called with expected values
	if gatewayReq.PodIP != "10.0.0.1" {
		t.Errorf("expected gateway pod_ip %q, got %q", "10.0.0.1", gatewayReq.PodIP)
	}
	if gatewayReq.PodPort != podPort {
		t.Errorf("expected gateway pod_port %d, got %d", podPort, gatewayReq.PodPort)
	}

	var resp struct {
		ID     string `json:"id"`
		Name   string `json:"name"`
		Status string `json:"status"`
	}
	json.NewDecoder(w.Body).Decode(&resp)
	if resp.ID != fixedSessionID {
		t.Errorf("expected id %q, got %q", fixedSessionID, resp.ID)
	}
	if resp.Name != "my-session" {
		t.Errorf("expected name %q, got %q", "my-session", resp.Name)
	}
	if resp.Status != StatusPending {
		t.Errorf("expected status %q, got %q", StatusPending, resp.Status)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet sqlmock expectations: %v", err)
	}

	// Verify structured log fields
	var logEntry map[string]any
	if err := json.Unmarshal(logBuf.Bytes(), &logEntry); err != nil {
		t.Fatalf("failed to parse log output: %v", err)
	}
	for _, field := range []string{
		"total_ms", "create_pod_ms", "wait_for_ready_ms",
		"pod_scheduled_ms", "container_start_ms", "readiness_ms",
		"register_gateway_ms",
	} {
		if _, ok := logEntry[field]; !ok {
			t.Errorf("log missing field %q", field)
		}
	}

	// Verify metrics were observed for each step
	metricsAfter := gatherHistogramCounts(t)
	for _, step := range []string{
		"create_pod", "wait_for_ready",
		"pod_scheduled", "container_start", "readiness",
		"register_with_gateway", "total",
	} {
		if metricsAfter[step] <= metricsBefore[step] {
			t.Errorf("expected metric observation for step %q", step)
		}
	}
}

func gatherHistogramCounts(t *testing.T) map[string]uint64 {
	t.Helper()
	counts := map[string]uint64{}
	mfs, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatalf("failed to gather metrics: %v", err)
	}
	for _, mf := range mfs {
		if mf.GetName() != "create_session_duration_seconds" {
			continue
		}
		for _, m := range mf.GetMetric() {
			for _, lp := range m.GetLabel() {
				if lp.GetName() == "step" {
					counts[lp.GetValue()] = m.GetHistogram().GetSampleCount()
				}
			}
		}
	}
	return counts
}
