package handler

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestCreateSession(t *testing.T) {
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
				Name:              "factorio-session-test",
				Namespace:         namespace,
				CreationTimestamp: metav1.Now(),
			},
			Status: corev1.PodStatus{
				PodIP: "10.0.0.1",
				Conditions: []corev1.PodCondition{
					{
						Type:               corev1.PodScheduled,
						Status:             corev1.ConditionTrue,
						LastTransitionTime: now,
					},
					{
						Type:               corev1.ContainersReady,
						Status:             corev1.ConditionTrue,
						LastTransitionTime: now,
					},
				},
			},
		})
	}()

	body, _ := json.Marshal(map[string]string{
		"name":      "test",
		"save_name": "test_world",
	})
	req := httptest.NewRequest(http.MethodPost, "/sessions", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("failed to create sqlmock: %v", err)
	}
	defer db.Close()
	mock.ExpectExec("INSERT INTO sessions").
		WithArgs("factorio-session-test").
		WillReturnResult(sqlmock.NewResult(1, 1))

	CreateSession(fakeClient, gateway.URL, "test-bucket", db)(w, req)

	if w.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d", w.Code)
	}

	// verify pod was created with expected values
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
	if pod.Name != "factorio-session-test" {
		t.Errorf("expected pod name %q, got %q", "factorio-session-test", pod.Name)
	}
	if len(pod.Spec.InitContainers) == 0 {
		t.Fatal("expected init container")
	}
	if pod.Spec.InitContainers[0].Name != "fetch-save" {
		t.Errorf("expected init container name %q, got %q", "fetch-save", pod.Spec.InitContainers[0].Name)
	}

	// verify gateway was called with expected values
	if gatewayReq.PodIP != "10.0.0.1" {
		t.Errorf("expected gateway pod_ip %q, got %q", "10.0.0.1", gatewayReq.PodIP)
	}
	if gatewayReq.PodPort != podPort {
		t.Errorf("expected gateway pod_port %d, got %d", podPort, gatewayReq.PodPort)
	}

	var resp struct {
		PodName string `json:"pod_name"`
		Port    int    `json:"port"`
	}
	json.NewDecoder(w.Body).Decode(&resp)
	if resp.Port != 30000 {
		t.Errorf("expected port 30000, got %d", resp.Port)
	}
}
