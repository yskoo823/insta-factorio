//go:build integ

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"testing"
)

func serverURL() string {
	url := os.Getenv("SERVER_URL")
	if url == "" {
		return "http://localhost:8080"
	}
	return url
}

func TestCreateSession(t *testing.T) {
	body, _ := json.Marshal(map[string]string{
		"name":      "integ-test",
		"save_name": "test_world",
	})

	resp, err := http.Post(serverURL()+"/sessions", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 201, got %d: %s", resp.StatusCode, body)
	}

	var result struct {
		PodName   string `json:"pod_name"`
		Namespace string `json:"namespace"`
		Port      int    `json:"port"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if result.PodName == "" {
		t.Error("expected pod_name in response")
	}
	if result.Port == 0 {
		t.Error("expected port in response")
	}

	t.Logf("session created: pod=%s port=%d", result.PodName, result.Port)

	// cleanup
	req, _ := http.NewRequest(http.MethodDelete, fmt.Sprintf("%s/sessions/integ-test", serverURL()), nil)
	http.DefaultClient.Do(req)
}
