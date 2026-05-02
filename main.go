package main

import (
	"log"
	"net/http"
	"os"

	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/yunseong/insta-factorio/k8s"
	"github.com/yunseong/insta-factorio/services/handler"
	_ "github.com/yunseong/insta-factorio/services/metrics"
)

func main() {
	client, err := k8s.NewClient()
	if err != nil {
		log.Fatalf("failed to create kubernetes client: %v", err)
	}

	gatewayURL := os.Getenv("GATEWAY_URL")
	if gatewayURL == "" {
		gatewayURL = "http://gateway.insta-factorio-gateway.svc.cluster.local:8081"
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /sessions", handler.CreateSession(client, gatewayURL))
	mux.HandleFunc("DELETE /sessions/{name}", handler.DeleteSession(client, gatewayURL))
	mux.Handle("GET /metrics", promhttp.Handler())

	log.Println("listening on :8080")
	log.Fatal(http.ListenAndServe(":8080", mux))
}
