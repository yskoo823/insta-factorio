package main

import (
	"context"
	"log"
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

	cmd := exec.Command(
		"/opt/factorio/bin/x64/factorio",
		"--start-server", "/factorio/saves/save.zip",
		"--server-settings", "/factorio/config/server-settings.json",
	)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		log.Fatalf("failed to start factorio: %v", err)
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM)

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	select {
	case <-sig:
		log.Println("received SIGTERM, signaling factorio to save and quit...")
		cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(60 * time.Second):
			log.Println("factorio did not exit in time, killing")
			cmd.Process.Kill()
			<-done
		}
	case err := <-done:
		if err != nil {
			log.Printf("factorio exited with error: %v", err)
		}
	}

	log.Println("uploading save to S3...")
	if err := uploadSave(savesBucket, saveName, region); err != nil {
		log.Fatalf("failed to upload save: %v", err)
	}
	log.Printf("uploaded save to s3://%s/%s.zip", savesBucket, saveName)
}

func uploadSave(bucket, saveName, region string) error {
	f, err := os.Open("/factorio/saves/save.zip")
	if err != nil {
		return err
	}
	defer f.Close()

	cfg, err := config.LoadDefaultConfig(context.Background(), config.WithRegion(region))
	if err != nil {
		return err
	}

	client := s3.NewFromConfig(cfg)
	key := saveName + ".zip"
	_, err = client.PutObject(context.Background(), &s3.PutObjectInput{
		Bucket: &bucket,
		Key:    &key,
		Body:   f,
	})
	return err
}
