package main

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

func main() {
	savesBucket := os.Getenv("SAVES_BUCKET")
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

	t := time.Now()
	if err := downloadSave(s3Client, savesBucket, saveName); err != nil {
		slog.Error("failed to download save", "err", err)
		os.Exit(1)
	}
	slog.Info("save downloaded", "save", saveName, "download_ms", time.Since(t).Milliseconds())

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
	if err := uploadSave(s3Client, savesBucket, saveName); err != nil {
		slog.Error("failed to upload save", "err", err)
		os.Exit(1)
	}
	slog.Info("save uploaded", "save", saveName, "upload_ms", time.Since(t).Milliseconds())
}

func downloadSave(client *s3.Client, bucket, saveName string) error {
	key := saveName + ".zip"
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

func uploadSave(client *s3.Client, bucket, saveName string) error {
	f, err := os.Open("/factorio/saves/save.zip")
	if err != nil {
		return err
	}
	defer f.Close()

	key := saveName + ".zip"
	_, err = client.PutObject(context.Background(), &s3.PutObjectInput{
		Bucket: &bucket,
		Key:    &key,
		Body:   f,
	})
	return err
}
