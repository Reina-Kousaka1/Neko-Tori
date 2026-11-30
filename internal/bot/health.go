package bot

import (
	"context"
	"net/http"
	"time"
)

const healthReadinessTimeout = 2 * time.Second

type databaseReadiness interface {
	Ready(context.Context) error
}

// healthHandler is only bound to loopback inside the Neko-Tori container.
// Liveness reports the process; readiness requires both Discord Gateway and
// the authenticated NekoDB store to be usable. Dependency errors stay private.
func healthHandler(gatewayReady func() bool, database databaseReadiness) http.Handler {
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
	return mux
}
