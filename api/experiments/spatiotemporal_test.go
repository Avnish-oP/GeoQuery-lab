package experiments

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSpatiotemporalRejectsInvalidRequestsBeforeQuerying(t *testing.T) {
	handler := Handler(nil)
	for _, test := range []struct{ path, body string }{
		{"/api/spatiotemporal", `{"radii_meters":[500,500]}`},
		{"/api/spatiotemporal", `{"radii_meters":[1,2,3,4,5]}`},
		{"/api/spatiotemporal", `{"start_at":"2025-01-01T00:00:00"}`},
		{"/api/spatiotemporal/search", `{"start_at":"2025-01-01T00:00:00Z","end_at":"2025-01-01T00:00:00Z"}`},
		{"/api/spatiotemporal/search", `{"start_at":"2025-01-01T00:00:00Z","end_at":"2025-01-02T00:00:00Z","radius_meters":-1}`},
	} {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, test.path, strings.NewReader(test.body)))
		if recorder.Code != http.StatusBadRequest {
			t.Errorf("POST %s with %s returned %d", test.path, test.body, recorder.Code)
		}
	}
}
