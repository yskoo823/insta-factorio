package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
)

func main() {
	minPort := envInt("PORT_RANGE_START", 30000)
	maxPort := envInt("PORT_RANGE_END", 40000)

	reg := newRegistry(minPort, maxPort)

	mux := http.NewServeMux()
	mux.HandleFunc("POST /mappings", handleAllocate(reg))
	mux.HandleFunc("DELETE /mappings/{port}", handleRelease(reg))

	log.Printf("gateway listening on :8081, UDP range %d-%d", minPort, maxPort)
	log.Fatal(http.ListenAndServe(":8081", mux))
}

type allocateRequest struct {
	PodIP   string `json:"pod_ip"`
	PodPort int    `json:"pod_port"`
}

type allocateResponse struct {
	Port int `json:"port"`
}

func handleAllocate(reg *registry) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req allocateRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid request body", http.StatusBadRequest)
			return
		}
		if req.PodIP == "" || req.PodPort == 0 {
			http.Error(w, "pod_ip and pod_port are required", http.StatusBadRequest)
			return
		}

		port, err := reg.allocate(req.PodIP, req.PodPort)
		if err != nil {
			http.Error(w, fmt.Sprintf("failed to allocate port: %v", err), http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(allocateResponse{Port: port})
	}
}

func handleRelease(reg *registry) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		port, err := strconv.Atoi(r.PathValue("port"))
		if err != nil {
			http.Error(w, "invalid port", http.StatusBadRequest)
			return
		}

		if err := reg.release(port); err != nil {
			http.Error(w, fmt.Sprintf("failed to release port: %v", err), http.StatusInternalServerError)
			return
		}

		w.WriteHeader(http.StatusNoContent)
	}
}

func envInt(key string, defaultVal int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return defaultVal
}
