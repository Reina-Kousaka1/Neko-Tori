package bot

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type readinessProbe struct {
	err              error
	capabilityErr    error
	missing          []string
	called           bool
	capabilityCalled bool
	timeout          bool
}

func (p *readinessProbe) Ready(ctx context.Context) error {
	p.called = true
	_, p.timeout = ctx.Deadline()
	return p.err
}

func (p *readinessProbe) VerifyRequiredOperations(ctx context.Context) ([]string, error) {
	p.capabilityCalled = true
	_, p.timeout = ctx.Deadline()
	return p.missing, p.capabilityErr
}

type blockingReadinessProbe struct{ returned chan struct{} }

func (p blockingReadinessProbe) Ready(ctx context.Context) error {
	<-ctx.Done()
	close(p.returned)
	return ctx.Err()
}

func (blockingReadinessProbe) VerifyRequiredOperations(context.Context) ([]string, error) {
	return nil, nil
}

func TestHealthHandlerTracksGatewayReadiness(t *testing.T) {
	ready := false
	database := &readinessProbe{}
	handler := healthHandler(func() bool { return ready }, database)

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
	if recorder.Code != http.StatusOK || !database.called || !database.capabilityCalled || !database.timeout {
		t.Fatalf("ready status=%d database-called=%v capability-called=%v", recorder.Code, database.called, database.capabilityCalled)
	}
}

func TestHealthReadinessRequiresAllAdapterCapabilities(t *testing.T) {
	for _, probe := range []*readinessProbe{
		{missing: []string{"command-execute"}},
		{capabilityErr: errors.New("synthetic sensitive capability detail")},
	} {
		handler := healthHandler(func() bool { return true }, probe)
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/health/ready", nil))
		if recorder.Code != http.StatusServiceUnavailable || strings.TrimSpace(recorder.Body.String()) != "not ready" ||
			strings.Contains(recorder.Body.String(), "sensitive") || !probe.capabilityCalled {
			t.Fatalf("capability failure leaked or marked ready: status=%d body=%q called=%v", recorder.Code, recorder.Body.String(), probe.capabilityCalled)
		}
	}
}

func TestHealthReadinessFailsClosedWithoutDatabaseOrGateway(t *testing.T) {
	probe := &readinessProbe{}
	for _, tc := range []struct {
		name       string
		gateway    func() bool
		db         databaseReadiness
		wantCalled bool
	}{{"gateway disconnected", func() bool { return false }, probe, false},
		{"database missing", func() bool { return true }, nil, false}} {
		t.Run(tc.name, func(t *testing.T) {
			probe.called = false
			handler := healthHandler(tc.gateway, tc.db)
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/health/ready", nil))
			if recorder.Code != http.StatusServiceUnavailable || probe.called != tc.wantCalled {
				t.Fatalf("status=%d probe-called=%v", recorder.Code, probe.called)
			}
		})
	}
}

func TestHealthReadinessHidesDatabaseErrorsAndLivenessDoesNotProbe(t *testing.T) {
	probe := &readinessProbe{err: errors.New("synthetic sensitive dependency detail")}
	handler := healthHandler(func() bool { return true }, probe)

	live := httptest.NewRecorder()
	handler.ServeHTTP(live, httptest.NewRequest(http.MethodGet, "/health/live", nil))
	if live.Code != http.StatusOK || probe.called {
		t.Fatalf("liveness status=%d database-probed=%v", live.Code, probe.called)
	}

	ready := httptest.NewRecorder()
	handler.ServeHTTP(ready, httptest.NewRequest(http.MethodGet, "/health/ready", nil))
	if ready.Code != http.StatusServiceUnavailable || strings.Contains(ready.Body.String(), "sensitive") || strings.TrimSpace(ready.Body.String()) != "not ready" {
		t.Fatalf("readiness leaked details or returned wrong status: %d %q", ready.Code, ready.Body.String())
	}
}

func TestHealthReadinessHonorsRequestCancellation(t *testing.T) {
	returned := make(chan struct{})
	handler := healthHandler(func() bool { return true }, blockingReadinessProbe{returned: returned})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/health/ready", nil).WithContext(ctx))
	if recorder.Code != http.StatusServiceUnavailable || strings.TrimSpace(recorder.Body.String()) != "not ready" {
		t.Fatalf("cancelled readiness status=%d body=%q", recorder.Code, recorder.Body.String())
	}
	select {
	case <-returned:
	default:
		t.Fatal("database readiness probe did not observe request cancellation")
	}
}

func TestHealthComponentsDistinguishesDisabledAndUnavailableMusic(t *testing.T) {
	ready := func() bool { return true }
	database := &readinessProbe{}
	for _, tc := range []struct {
		name       string
		music      []func() bool
		wantStatus string
		wantMusic  string
	}{
		{name: "music disabled", wantStatus: "healthy", wantMusic: "disabled"},
		{name: "music connected", music: []func() bool{func() bool { return true }}, wantStatus: "healthy", wantMusic: "healthy"},
		{name: "music unavailable", music: []func() bool{func() bool { return false }}, wantStatus: "degraded", wantMusic: "unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := healthHandler(ready, database, tc.music...)
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/health/components", nil))
			if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"status":"`+tc.wantStatus+`"`) ||
				!strings.Contains(recorder.Body.String(), `"database_capabilities":"healthy"`) ||
				!strings.Contains(recorder.Body.String(), `"lavalink":"`+tc.wantMusic+`"`) {
				t.Fatalf("component health status=%d body=%q", recorder.Code, recorder.Body.String())
			}
		})
	}
}

func TestHealthComponentsDegradesWhenDatabaseCapabilitiesAreMissing(t *testing.T) {
	probe := &readinessProbe{missing: []string{"moderation-history"}}
	handler := healthHandler(func() bool { return true }, probe)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/health/components", nil))
	body := recorder.Body.String()
	if recorder.Code != http.StatusServiceUnavailable || !strings.Contains(body, `"status":"unhealthy"`) ||
		!strings.Contains(body, `"database":"healthy"`) ||
		!strings.Contains(body, `"database_capabilities":"unhealthy"`) || strings.Contains(body, "moderation-history") {
		t.Fatalf("missing grants were not represented safely: status=%d body=%q", recorder.Code, body)
	}
}

func TestHealthComponentsReportCoreFailureWithoutDetails(t *testing.T) {
	handler := healthHandler(func() bool { return true }, &readinessProbe{err: errors.New("synthetic sensitive dependency detail")})
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/health/components", nil))
	if recorder.Code != http.StatusServiceUnavailable || !strings.Contains(recorder.Body.String(), `"status":"unhealthy"`) ||
		!strings.Contains(recorder.Body.String(), `"database":"unhealthy"`) || strings.Contains(recorder.Body.String(), "sensitive") {
		t.Fatalf("component health leaked details or returned wrong status: %d %q", recorder.Code, recorder.Body.String())
	}
}

func TestHealthComponentsReportAutoModDeliveryLoss(t *testing.T) {
	metrics := func() (uint64, uint64, uint64, uint64) { return 2, 1, 3, 4 }
	handler := healthHandlerWithAutoMod(func() bool { return true }, &readinessProbe{}, nil, metrics)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/health/components", nil))
	body := recorder.Body.String()
	if recorder.Code != http.StatusOK || !strings.Contains(body, `"status":"degraded"`) ||
		!strings.Contains(body, `"automod":{"status":"degraded","dropped":2,"failed":1,"pending":3,"queued":4}`) {
		t.Fatalf("AutoMod delivery loss was not exposed: status=%d body=%q", recorder.Code, body)
	}
}

func TestHealthComponentsQueuedAutoModWorkRemainsHealthy(t *testing.T) {
	metrics := func() (uint64, uint64, uint64, uint64) { return 0, 0, 0, 4 }
	handler := healthHandlerWithAutoMod(func() bool { return true }, &readinessProbe{}, nil, metrics)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/health/components", nil))
	body := recorder.Body.String()
	if recorder.Code != http.StatusOK || !strings.Contains(body, `"status":"healthy"`) ||
		!strings.Contains(body, `"automod":{"status":"healthy","dropped":0,"failed":0,"pending":0,"queued":4}`) {
		t.Fatalf("queued AutoMod work changed health status: status=%d body=%q", recorder.Code, body)
	}
}
