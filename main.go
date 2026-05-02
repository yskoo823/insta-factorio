package main

import (
	"log"
	"log/slog"
	"net/http"
	"os"

	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/yunseong/insta-factorio/k8s"
	"github.com/yunseong/insta-factorio/services/handler"
	_ "github.com/yunseong/insta-factorio/services/metrics"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))

	client, err := k8s.NewClient()
	if err != nil {
		log.Fatalf("failed to create kubernetes client: %v", err)
	}

	gatewayURL := os.Getenv("GATEWAY_URL")
	if gatewayURL == "" {
		gatewayURL = "http://gateway.insta-factorio-gateway.svc.cluster.local:8081"
	}

	savesBucket := os.Getenv("SAVES_BUCKET")
	if savesBucket == "" {
		log.Fatal("SAVES_BUCKET env var is required")
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /sessions", handler.CreateSession(client, gatewayURL, savesBucket))
	mux.HandleFunc("DELETE /sessions/{name}", handler.DeleteSession(client, gatewayURL))
	mux.Handle("GET /metrics", promhttp.Handler())

	log.Println("listening on :8080")
	log.Fatal(http.ListenAndServe(":8080", mux))
}
