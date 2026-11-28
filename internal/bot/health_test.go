package bot

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHealthHandlerTracksGatewayReadiness(t *testing.T) {
	ready := false
	handler := healthHandler(func() bool { return ready })

	for _, tc := range []struct {
		path string
		want int
	}{{"/health/live", http.StatusOK}, {"/health/ready", http.StatusServiceUnavailable}} {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if recorder.Code != tc.want {
			t.Fatalf("%s status=%d want=%d", tc.path, recorder.Code, tc.want)
		}
	}

	ready = true
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/health/ready", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("ready status=%d want=%d", recorder.Code, http.StatusOK)
	}
}
