package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

const (
	readinessGateCondition = "insta-factorio.io/server-bound"
	factorioUDPPortHex     = "8595" // 34197 in hex
	saTokenPath            = "/var/run/secrets/kubernetes.io/serviceaccount/token"
	saCAPath               = "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"
)

func main() {
	savesBucket := os.Getenv("SAVES_BUCKET")
	userID := os.Getenv("USER_ID")
	workspaceID := os.Getenv("WORKSPACE_ID")
	saveName := os.Getenv("SAVE_NAME")
	region := os.Getenv("AWS_REGION")
	if region == "" {
		region = "us-west-2"
	}

	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))

	cfg, err := config.LoadDefaultConfig(context.Background(), config.WithRegion(region))
	if err != nil {
		slog.Error("failed to load AWS config", "err", err)
		os.Exit(1)
	}
	s3Client := s3.NewFromConfig(cfg)

	saveKey := userID + "/" + workspaceID + "/" + saveName + ".zip"

	t := time.Now()
	if err := downloadSave(s3Client, savesBucket, saveKey); err != nil {
		slog.Error("failed to download save", "err", err)
		os.Exit(1)
	}
	slog.Info("save downloaded", "key", saveKey, "download_ms", time.Since(t).Milliseconds())

	t = time.Now()
	cmd := exec.Command(
		"/opt/factorio/bin/x64/factorio",
		"--start-server", "/factorio/saves/save.zip",
		"--server-settings", "/factorio/config/server-settings.json",
	)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		slog.Error("failed to start factorio", "err", err)
		os.Exit(1)
	}
	factorioStarted := time.Now()

	go func() {
		if err := waitForUDPBind(30 * time.Second); err != nil {
			slog.Error("factorio did not bind UDP port", "err", err)
			return
		}
		slog.Info("factorio bound UDP port", "bind_ms", time.Since(factorioStarted).Milliseconds())

		signalStart := time.Now()
		if err := signalReady(); err != nil {
			slog.Error("failed to signal readiness", "err", err)
			return
		}
		slog.Info("readiness signaled", "signal_ms", time.Since(signalStart).Milliseconds())
	}()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM)

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	select {
	case <-sig:
		slog.Info("received SIGTERM, signaling factorio to save and quit")
		cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(60 * time.Second):
			slog.Warn("factorio did not exit in time, killing")
			cmd.Process.Kill()
			<-done
		}
	case err := <-done:
		if err != nil {
			slog.Error("factorio exited with error", "err", err)
		}
	}

	t = time.Now()
	if err := uploadSave(s3Client, savesBucket, saveKey); err != nil {
		slog.Error("failed to upload save", "err", err)
		os.Exit(1)
	}
	slog.Info("save uploaded", "key", saveKey, "upload_ms", time.Since(t).Milliseconds())
}

func downloadSave(client *s3.Client, bucket, key string) error {
	resp, err := client.GetObject(context.Background(), &s3.GetObjectInput{
		Bucket: &bucket,
		Key:    &key,
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	f, err := os.Create("/factorio/saves/save.zip")
	if err != nil {
		return err
	}
	defer f.Close()

	_, err = f.ReadFrom(resp.Body)
	return err
}

func uploadSave(client *s3.Client, bucket, key string) error {
	f, err := os.Open("/factorio/saves/save.zip")
	if err != nil {
		return err
	}
	defer f.Close()

	_, err = client.PutObject(context.Background(), &s3.PutObjectInput{
		Bucket: &bucket,
		Key:    &key,
		Body:   f,
	})
	return err
}

func waitForUDPBind(timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile("/proc/net/udp")
		if err == nil && bytes.Contains(bytes.ToLower(data), []byte(factorioUDPPortHex)) {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return fmt.Errorf("timeout waiting for UDP port to bind")
}

func signalReady() error {
	podName := os.Getenv("POD_NAME")
	podNamespace := os.Getenv("POD_NAMESPACE")
	if podName == "" || podNamespace == "" {
		return fmt.Errorf("POD_NAME and POD_NAMESPACE must be set")
	}
	apiHost := os.Getenv("KUBERNETES_SERVICE_HOST")
	apiPort := os.Getenv("KUBERNETES_SERVICE_PORT")
	if apiHost == "" || apiPort == "" {
		return fmt.Errorf("KUBERNETES_SERVICE_HOST and KUBERNETES_SERVICE_PORT must be set")
	}

	token, err := os.ReadFile(saTokenPath)
	if err != nil {
		return fmt.Errorf("read token: %w", err)
	}
	caCert, err := os.ReadFile(saCAPath)
	if err != nil {
		return fmt.Errorf("read CA: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caCert) {
		return fmt.Errorf("parse CA cert")
	}

	url := fmt.Sprintf("https://%s:%s/api/v1/namespaces/%s/pods/%s/status",
		apiHost, apiPort, podNamespace, podName)
	body := fmt.Sprintf(
		`{"status":{"conditions":[{"type":%q,"status":"True","lastTransitionTime":%q,"reason":"FactorioBound"}]}}`,
		readinessGateCondition, time.Now().UTC().Format(time.RFC3339),
	)

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPatch, url, strings.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	req.Header.Set("Content-Type", "application/strategic-merge-patch+json")
	req.Header.Set("Accept", "application/json")

	client := &http.Client{
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}},
		Timeout:   5 * time.Second,
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		respBody, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("status %d: %s", resp.StatusCode, string(respBody))
	}
	return nil
}
