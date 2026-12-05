package experiments

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBenchmarkHandlerValidatesQueryAndBounds(t *testing.T) {
	handler := BenchmarkHandler(nil)
	for _, body := range []string{
		`{"query_type":"raw-sql"}`,
		`{"query_type":"nearest_knn","k":1001}`,
		`{"query_type":"radius","longitude":181,"radius_meters":1000}`,
		`{"query_type":"spatiotemporal","start_at":"2025-01-02T00:00:00Z","end_at":"2025-01-01T00:00:00Z"}`,
	} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/benchmark-query", strings.NewReader(body)))
		if response.Code != http.StatusBadRequest {
			t.Errorf("request %s returned status %d", body, response.Code)
		}
	}
}
