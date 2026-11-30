package bot

import (
	"context"
	"encoding/json"
	"net/http"
	"time"
)

const healthReadinessTimeout = 2 * time.Second

type databaseReadiness interface {
	Ready(context.Context) error
}

type componentHealth struct {
	Status     string `json:"status"`
	Components struct {
		Gateway  string `json:"gateway"`
		Database string `json:"database"`
		Lavalink string `json:"lavalink"`
	} `json:"components"`
}

// healthHandler is only bound to loopback inside the Neko-Tori container.
// Liveness reports the process; readiness requires both Discord Gateway and
// the authenticated NekoDB store to be usable. Dependency errors stay private.
func healthHandler(gatewayReady func() bool, database databaseReadiness, musicReady ...func() bool) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health/live", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("live\n"))
	})
	mux.HandleFunc("GET /health/ready", func(w http.ResponseWriter, request *http.Request) {
		if gatewayReady == nil || !gatewayReady() || database == nil {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		ctx, cancel := context.WithTimeout(request.Context(), healthReadinessTimeout)
		defer cancel()
		if err := database.Ready(ctx); err != nil {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ready\n"))
	})
	mux.HandleFunc("GET /health/components", func(w http.ResponseWriter, request *http.Request) {
		result := componentHealth{}
		gatewayOK := gatewayReady != nil && gatewayReady()
		result.Components.Gateway = componentStatus(gatewayOK)
		databaseOK := false
		if database != nil {
			ctx, cancel := context.WithTimeout(request.Context(), healthReadinessTimeout)
			databaseOK = database.Ready(ctx) == nil
			cancel()
		}
		result.Components.Database = componentStatus(databaseOK)
		musicEnabled := len(musicReady) > 0 && musicReady[0] != nil
		if !musicEnabled {
			result.Components.Lavalink = "disabled"
		} else if musicReady[0]() {
			result.Components.Lavalink = "healthy"
		} else {
			result.Components.Lavalink = "unavailable"
		}
		switch {
		case !gatewayOK || !databaseOK:
			result.Status = "unhealthy"
		case musicEnabled && result.Components.Lavalink != "healthy":
			result.Status = "degraded"
		default:
			result.Status = "healthy"
		}
		w.Header().Set("Content-Type", "application/json")
		if result.Status == "unhealthy" {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		_ = json.NewEncoder(w).Encode(result)
	})
	return mux
}

func componentStatus(healthy bool) string {
	if healthy {
		return "healthy"
	}
	return "unhealthy"
}
