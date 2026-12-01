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
	VerifyRequiredOperations(context.Context) ([]string, error)
}

type componentHealth struct {
	Status     string `json:"status"`
	Components struct {
		Gateway              string `json:"gateway"`
		Database             string `json:"database"`
		DatabaseCapabilities string `json:"database_capabilities"`
		Lavalink             string `json:"lavalink"`
		AutoMod              struct {
			Status  string `json:"status"`
			Dropped uint64 `json:"dropped"`
			Failed  uint64 `json:"failed"`
			Pending uint64 `json:"pending"`
			Queued  uint64 `json:"queued"`
		} `json:"automod"`
	} `json:"components"`
}

// healthHandler is only bound to loopback inside the Neko-Tori container.
// Liveness reports the process; readiness requires both Discord Gateway and
// the authenticated NekoDB store to be usable. Dependency errors stay private.
func healthHandler(gatewayReady func() bool, database databaseReadiness, musicReady ...func() bool) http.Handler {
	var music func() bool
	if len(musicReady) > 0 {
		music = musicReady[0]
	}
	return healthHandlerWithAutoMod(gatewayReady, database, music, nil)
}

func healthHandlerWithAutoMod(gatewayReady func() bool, database databaseReadiness, musicReady func() bool,
	autoModMetrics func() (dropped, failed, pending, queued uint64)) http.Handler {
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
		if !databaseReady(ctx, database) {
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
		databaseOK, capabilitiesOK := false, false
		if database != nil {
			ctx, cancel := context.WithTimeout(request.Context(), healthReadinessTimeout)
			databaseOK, capabilitiesOK = databaseHealth(ctx, database)
			cancel()
		}
		result.Components.Database = componentStatus(databaseOK)
		result.Components.DatabaseCapabilities = componentStatus(capabilitiesOK)
		musicEnabled := musicReady != nil
		if !musicEnabled {
			result.Components.Lavalink = "disabled"
		} else if musicReady() {
			result.Components.Lavalink = "healthy"
		} else {
			result.Components.Lavalink = "unavailable"
		}
		autoModDegraded := false
		if autoModMetrics == nil {
			result.Components.AutoMod.Status = "disabled"
		} else {
			result.Components.AutoMod.Dropped, result.Components.AutoMod.Failed, result.Components.AutoMod.Pending,
				result.Components.AutoMod.Queued = autoModMetrics()
			if result.Components.AutoMod.Dropped > 0 || result.Components.AutoMod.Failed > 0 || result.Components.AutoMod.Pending > 0 {
				result.Components.AutoMod.Status = "degraded"
				autoModDegraded = true
			} else {
				result.Components.AutoMod.Status = "healthy"
			}
		}
		switch {
		case !gatewayOK || !databaseOK || !capabilitiesOK:
			result.Status = "unhealthy"
		case autoModDegraded || musicEnabled && result.Components.Lavalink != "healthy":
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

func databaseReady(ctx context.Context, database databaseReadiness) bool {
	databaseOK, capabilitiesOK := databaseHealth(ctx, database)
	return databaseOK && capabilitiesOK
}

func databaseHealth(ctx context.Context, database databaseReadiness) (bool, bool) {
	if database == nil || database.Ready(ctx) != nil {
		return false, false
	}
	missing, err := database.VerifyRequiredOperations(ctx)
	return true, err == nil && len(missing) == 0
}

func componentStatus(healthy bool) string {
	if healthy {
		return "healthy"
	}
	return "unhealthy"
}
