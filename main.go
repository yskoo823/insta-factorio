package main

import (
	"context"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"os"
	"strings"

	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/cognitoidentityprovider"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/yunseong/insta-factorio/db"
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

	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		log.Fatal("DATABASE_URL env var is required")
	}

	cognitoClientID := os.Getenv("COGNITO_CLIENT_ID")
	if cognitoClientID == "" {
		log.Fatal("COGNITO_CLIENT_ID env var is required")
	}

	cognitoUserPoolID := os.Getenv("COGNITO_USER_POOL_ID")
	if cognitoUserPoolID == "" {
		log.Fatal("COGNITO_USER_POOL_ID env var is required")
	}

	corsAllowedOrigins := os.Getenv("CORS_ALLOWED_ORIGINS")
	if corsAllowedOrigins == "" {
		log.Fatal("CORS_ALLOWED_ORIGINS env var is required")
	}

	awsRegion := os.Getenv("AWS_REGION")
	if awsRegion == "" {
		awsRegion = "us-west-2"
	}

	database, err := db.Open(databaseURL)
	if err != nil {
		log.Fatalf("failed to open database: %v", err)
	}
	defer database.Close()

	awsCfg, err := config.LoadDefaultConfig(context.Background(), config.WithRegion(awsRegion))
	if err != nil {
		log.Fatalf("failed to load AWS config: %v", err)
	}
	cognitoClient := cognitoidentityprovider.NewFromConfig(awsCfg)
	s3Client := s3.NewFromConfig(awsCfg)

	jwksURL := fmt.Sprintf("https://cognito-idp.%s.amazonaws.com/%s/.well-known/jwks.json", awsRegion, cognitoUserPoolID)
	keyfunc, err := handler.FetchJWKS(jwksURL)
	if err != nil {
		log.Fatalf("failed to fetch JWKS: %v", err)
	}
	auth := handler.RequireAuth(keyfunc, cognitoUserPoolID, awsRegion, database)

	mux := http.NewServeMux()
	mux.HandleFunc("POST /auth/register", handler.Register(cognitoClient, cognitoClientID, database))
	mux.HandleFunc("POST /auth/confirm", handler.Confirm(cognitoClient, cognitoClientID, database))
	mux.HandleFunc("POST /auth/login", handler.Login(cognitoClient, cognitoClientID))
	mux.Handle("DELETE /users/{id}", auth(handler.DeleteUser(cognitoClient, cognitoUserPoolID, database)))
	mux.Handle("POST /workspaces", auth(handler.CreateWorkspace(database)))
	mux.Handle("GET /workspaces", auth(handler.ListWorkspaces(database)))
	mux.Handle("DELETE /workspaces/{id}", auth(handler.DeleteWorkspace(s3Client, savesBucket, database)))
	mux.Handle("POST /workspaces/{id}/saves", auth(handler.UploadSave(s3Client, savesBucket, database)))
	mux.Handle("GET /workspaces/{id}/saves", auth(handler.ListSaves(database)))
	mux.Handle("DELETE /workspaces/{id}/saves/{save_id}", auth(handler.DeleteSave(s3Client, savesBucket, database)))
	mux.Handle("GET /builds", auth(handler.ListBuilds(database)))
	mux.Handle("GET /mods/portal/{name}", auth(handler.GetModInfo()))
	mux.Handle("POST /workspaces/{id}/runs", auth(handler.CreateRun(client, gatewayURL, savesBucket, database)))
	mux.Handle("GET /workspaces/{id}/runs", auth(handler.ListRuns(database)))
	mux.Handle("DELETE /workspaces/{id}/runs/{run_id}", auth(handler.DeleteRun(client, gatewayURL, database)))
	mux.Handle("GET /workspaces/{id}/sessions/{session_id}/events", auth(handler.SessionEvents(database)))
	mux.Handle("DELETE /workspaces/{id}/sessions/{session_id}", auth(handler.DeleteSession(client, gatewayURL, database)))
	mux.Handle("GET /metrics", promhttp.Handler())

	log.Println("listening on :8080")
	log.Fatal(http.ListenAndServe(":8080", handler.CORS(strings.Split(corsAllowedOrigins, ","))(mux)))
}
