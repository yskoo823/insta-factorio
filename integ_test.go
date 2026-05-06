//go:build integ

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/cognitoidentityprovider"
)

func serverURL() string {
	url := os.Getenv("SERVER_URL")
	if url == "" {
		return "http://localhost:8080"
	}
	return url
}

// authenticatedUser registers, confirms, and logs in a throwaway user.
// Registers a t.Cleanup that deletes the user from Cognito on test exit.
// Returns the access token for use in authenticated requests.
func authenticatedUser(t *testing.T) string {
	t.Helper()

	userPoolID := os.Getenv("COGNITO_USER_POOL_ID")
	if userPoolID == "" {
		t.Skip("COGNITO_USER_POOL_ID not set")
	}

	email := fmt.Sprintf("integ-test-%d@example.com", time.Now().UnixMilli())
	password := "TestPass123!"

	cfg, err := awsconfig.LoadDefaultConfig(context.Background())
	if err != nil {
		t.Fatalf("failed to load AWS config: %v", err)
	}
	admin := cognitoidentityprovider.NewFromConfig(cfg)

	t.Cleanup(func() {
		admin.AdminDeleteUser(context.Background(), &cognitoidentityprovider.AdminDeleteUserInput{
			UserPoolId: aws.String(userPoolID),
			Username:   aws.String(email),
		})
	})

	resp := post(t, "/auth/register", map[string]string{"email": email, "password": password})
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("register failed: %d", resp.StatusCode)
	}

	if _, err := admin.AdminConfirmSignUp(context.Background(), &cognitoidentityprovider.AdminConfirmSignUpInput{
		UserPoolId: aws.String(userPoolID),
		Username:   aws.String(email),
	}); err != nil {
		t.Fatalf("admin confirm failed: %v", err)
	}

	resp = post(t, "/auth/login", map[string]string{"email": email, "password": password})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("login failed: %d: %s", resp.StatusCode, body)
	}
	var loginResult struct {
		AccessToken string `json:"access_token"`
	}
	json.NewDecoder(resp.Body).Decode(&loginResult)
	if loginResult.AccessToken == "" {
		t.Fatal("login returned empty access_token")
	}
	return loginResult.AccessToken
}

type sessionEventMsg struct {
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
	Port   *int   `json:"port,omitempty"`
}

func TestCreateRun(t *testing.T) {
	token := authenticatedUser(t)

	// Create workspace
	workspaceID := createWorkspace(t, token, "integ-test")
	t.Cleanup(func() {
		authDo(t, token, http.MethodDelete, "/workspaces/"+workspaceID, nil)
	})

	// Upload a minimal save file
	uploadSave(t, token, workspaceID, "test_world")

	builds := getBuilds(t, token)

	build, ok := findBuild(builds, "factorio", "2.0.76")
	if !ok {
		t.Fatalf("missing build factorio:2.0.76")
	}

	buildID := build.ID

	// Create run
	req := authDo(t, token, http.MethodPost, "/workspaces/"+workspaceID+"/runs",
		struct {
			Saves  []string `json:"saves"`
			Builds []string `json:"builds"`
		}{
			Saves:  []string{"test_world"},
			Builds: []string{buildID},
		})
	defer req.Body.Close()

	if req.StatusCode != http.StatusAccepted {
		body, _ := io.ReadAll(req.Body)
		t.Fatalf("expected 202, got %d: %s", req.StatusCode, body)
	}

	type runSessionSummary struct {
		ID       string `json:"id"`
		SaveName string `json:"save_name"`
		Build    string `json:"build"`
		Status   string `json:"status"`
	}

	var result struct {
		ID       string              `json:"id"`
		Sessions []runSessionSummary `json:"sessions"`
	}

	if err := json.NewDecoder(req.Body).Decode(&result); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if result.ID == "" {
		t.Error("expected id in response")
	}
	if len(result.Sessions) != 1 {
		t.Errorf("expected 1 session in response, got %d", len(result.Sessions))
	}
	if result.Sessions[0].SaveName != "test_world" {
		t.Errorf("expected save_name 'test_world', got %s", result.Sessions[0].SaveName)
	}
	if result.Sessions[0].Build != "factorio:2.0.76" {
		t.Errorf("expected build 'factorio:2.0.76', got %s", result.Sessions[0].Build)
	}
	if result.Sessions[0].Status != "pending" {
		t.Errorf("expected status 'pending', got %s", result.Sessions[0].Status)
	}

	t.Logf("run accepted: id=%s", result.ID)

	// Stream events until ready or failed.
	events := streamSessionEvents(t, token, workspaceID, result.Sessions[0].ID)

	assertSessionEventStatuses(t, events)

	// cleanup session
	authDo(t, token, http.MethodDelete, "/workspaces/"+workspaceID+"/runs/"+result.ID, nil)
}

func assertSessionEventStatuses(t *testing.T, events []sessionEventMsg) {
	t.Helper()

	expectedOrder := []string{"pending", "creating", "starting", "ready"}
	startingIndex := slices.Index(expectedOrder, "starting")

	if len(events) == 0 {
		t.Fatal("expected at least one event")
	}

	lastIndex := -1
	for _, ev := range events {
		index := slices.Index(expectedOrder, ev.Status)
		if index == -1 {
			t.Fatalf("unexpected status %q in events: %+v", ev.Status, events)
		}
		if index < lastIndex {
			t.Fatalf("statuses out of order: %+v", events)
		}

		if index >= startingIndex && ev.Port == nil {
			t.Fatalf("expected port for status %q, got nil; events: %+v", ev.Status, events)
		}

		lastIndex = index
	}

	final := events[len(events)-1]
	if final.Status != "ready" {
		t.Fatalf("expected final status ready, got status=%q error=%q", final.Status, final.Error)
	}
}

// TestAuth exercises the full register → confirm → login flow.
//
// Email confirmation is bypassed via AdminConfirmSignUp so the test is
// self-contained. To test the /auth/confirm endpoint's happy path with a real
// code, set COGNITO_CONFIRM_CODE in the environment.
//
// Requires: COGNITO_USER_POOL_ID (from `terraform output -raw cognito_user_pool_id`
// in the persistent stack).
func TestAuth(t *testing.T) {
	userPoolID := os.Getenv("COGNITO_USER_POOL_ID")
	if userPoolID == "" {
		t.Skip("COGNITO_USER_POOL_ID not set; skipping auth integration test")
	}

	email := fmt.Sprintf("integ-test-%d@example.com", time.Now().UnixMilli())
	password := "TestPass123!"

	cfg, err := awsconfig.LoadDefaultConfig(context.Background())
	if err != nil {
		t.Fatalf("failed to load AWS config: %v", err)
	}
	admin := cognitoidentityprovider.NewFromConfig(cfg)

	t.Cleanup(func() {
		admin.AdminDeleteUser(context.Background(), &cognitoidentityprovider.AdminDeleteUserInput{
			UserPoolId: aws.String(userPoolID),
			Username:   aws.String(email),
		})
	})

	// Register
	t.Run("register", func(t *testing.T) {
		resp := post(t, "/auth/register", map[string]string{"email": email, "password": password})
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusCreated {
			body, _ := io.ReadAll(resp.Body)
			t.Fatalf("expected 201, got %d: %s", resp.StatusCode, body)
		}
	})

	// Duplicate register
	t.Run("register_duplicate", func(t *testing.T) {
		resp := post(t, "/auth/register", map[string]string{"email": email, "password": password})
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusConflict {
			t.Errorf("expected 409, got %d", resp.StatusCode)
		}
	})

	// Confirm with wrong code (user is still unconfirmed at this point)
	t.Run("confirm_wrong_code", func(t *testing.T) {
		resp := post(t, "/auth/confirm", map[string]string{"email": email, "code": "000000"})
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("expected 400, got %d", resp.StatusCode)
		}
	})

	// Confirm happy path — only runs when a real code is available
	t.Run("confirm", func(t *testing.T) {
		code := os.Getenv("COGNITO_CONFIRM_CODE")
		if code == "" {
			if _, err := admin.AdminConfirmSignUp(context.Background(), &cognitoidentityprovider.AdminConfirmSignUpInput{
				UserPoolId: aws.String(userPoolID),
				Username:   aws.String(email),
			}); err != nil {
				t.Fatalf("admin confirm failed: %v", err)
			}
			t.Skip("COGNITO_CONFIRM_CODE not set; used AdminConfirmSignUp to unblock login test")
		}

		resp := post(t, "/auth/confirm", map[string]string{"email": email, "code": code})
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			body, _ := io.ReadAll(resp.Body)
			t.Fatalf("expected 204, got %d: %s", resp.StatusCode, body)
		}
	})

	// Login
	t.Run("login", func(t *testing.T) {
		resp := post(t, "/auth/login", map[string]string{"email": email, "password": password})
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(resp.Body)
			t.Fatalf("expected 200, got %d: %s", resp.StatusCode, body)
		}
		var result struct {
			AccessToken  string `json:"access_token"`
			IDToken      string `json:"id_token"`
			RefreshToken string `json:"refresh_token"`
			ExpiresIn    int32  `json:"expires_in"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
			t.Fatalf("failed to decode login response: %v", err)
		}
		if result.AccessToken == "" {
			t.Error("expected access_token in response")
		}
		if result.IDToken == "" {
			t.Error("expected id_token in response")
		}
		if result.RefreshToken == "" {
			t.Error("expected refresh_token in response")
		}
		if result.ExpiresIn == 0 {
			t.Error("expected expires_in in response")
		}
		t.Logf("login ok: expires_in=%d", result.ExpiresIn)
	})

	// Login with wrong password
	t.Run("login_wrong_password", func(t *testing.T) {
		resp := post(t, "/auth/login", map[string]string{"email": email, "password": "wrongpassword"})
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("expected 401, got %d", resp.StatusCode)
		}
	})
}

func post(t *testing.T, path string, body map[string]string) *http.Response {
	t.Helper()
	b, _ := json.Marshal(body)
	resp, err := http.Post(serverURL()+path, "application/json", bytes.NewReader(b))
	if err != nil {
		t.Fatalf("POST %s failed: %v", path, err)
	}
	return resp
}

// authDo performs an authenticated request. body may be nil for methods with no payload.
func authDo(t *testing.T, token, method, path string, body any) *http.Response {
	t.Helper()
	var req *http.Request
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal request body: %v", err)
		}

		req, err = http.NewRequest(method, serverURL()+path, bytes.NewReader(b))
		if err != nil {
			t.Fatalf("create request: %v", err)
		}
		req.Header.Set("Content-Type", "application/json")
	} else {
		req, _ = http.NewRequest(method, serverURL()+path, nil)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s failed: %v", method, path, err)
	}
	return resp
}

func createWorkspace(t *testing.T, token, name string) string {
	t.Helper()
	resp := authDo(t, token, http.MethodPost, "/workspaces", map[string]string{"name": name})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("create workspace failed: %d: %s", resp.StatusCode, body)
	}
	var result struct {
		ID string `json:"id"`
	}
	json.NewDecoder(resp.Body).Decode(&result)
	if result.ID == "" {
		t.Fatal("create workspace returned empty id")
	}
	return result.ID
}

// uploadSave uploads factorio/assets/test_world.zip as the named save.
func uploadSave(t *testing.T, token, workspaceID, saveName string) {
	t.Helper()

	f, err := os.Open("factorio/assets/test_world.zip")
	if err != nil {
		t.Fatalf("open test_world.zip: %v", err)
	}
	defer f.Close()

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	mw.WriteField("name", saveName)
	fw, err := mw.CreateFormFile("file", saveName+".zip")
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	if _, err := io.Copy(fw, f); err != nil {
		t.Fatalf("copy save file: %v", err)
	}
	mw.Close()

	req, _ := http.NewRequest(http.MethodPost, serverURL()+"/workspaces/"+workspaceID+"/saves", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("upload save failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("upload save expected 201, got %d: %s", resp.StatusCode, b)
	}
}

type buildEntry struct {
	ID        string    `json:"id"`
	Game      string    `json:"game"`
	Version   string    `json:"version"`
	Image     string    `json:"image"`
	CreatedAt time.Time `json:"created_at"`
}

func getBuilds(t *testing.T, token string) []buildEntry {
	t.Helper()

	req, _ := http.NewRequest(http.MethodGet, serverURL()+"/builds", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /builds failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("events expected 200, got %d: %s", resp.StatusCode, body)
	}

	var builds []buildEntry
	if err := json.NewDecoder(resp.Body).Decode(&builds); err != nil {
		t.Fatalf("decode GET /builds response: %v", err)
	}
	return builds
}

func findBuild(builds []buildEntry, game, version string) (buildEntry, bool) {
	for _, b := range builds {
		if b.Game == game && b.Version == version {
			return b, true
		}
	}
	return buildEntry{}, false
}

func streamSessionEvents(t *testing.T, token, workspaceID, sessionID string) []sessionEventMsg {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	req, _ := http.NewRequestWithContext(ctx, http.MethodGet,
		serverURL()+"/workspaces/"+workspaceID+"/sessions/"+sessionID+"/events", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "text/event-stream")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("events stream failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("events expected 200, got %d: %s", resp.StatusCode, body)
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	var events []sessionEventMsg
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var ev sessionEventMsg
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev); err != nil {
			t.Fatalf("failed to parse event %q: %v", line, err)
		}
		events = append(events, ev)

		port := "<nil>"
		if ev.Port != nil {
			port = fmt.Sprintf("%d", *ev.Port)
		}
		t.Logf("event: status=%s error=%s port=%s", ev.Status, ev.Error, port)

		if ev.Status == "ready" || ev.Status == "failed" {
			return events
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("event stream error: %v", err)
	}
	return events
}
