package handler

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/url"
)

func GetModInfo() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")

		apiURL, _ := url.Parse("https://mods.factorio.com/api/mods/" + url.PathEscape(name) + "/full")

		slog.Info("mod portal request", "url", apiURL.String())

		resp, err := http.Get(apiURL.String())
		if err != nil {
			http.Error(w, "failed to contact mod portal", http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()

		body, err := io.ReadAll(resp.Body)
		if err != nil {
			http.Error(w, "failed to read mod portal response", http.StatusBadGateway)
			return
		}
		slog.Info("mod portal response", "status", resp.StatusCode, "body", string(body))

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, bytes.NewReader(body))
	}
}
