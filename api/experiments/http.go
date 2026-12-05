package experiments

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Handler exposes the experiment endpoint for an HTTP client or GUI.
func Handler(pool *pgxpool.Pool) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/spatiotemporal/search", func(w http.ResponseWriter, r *http.Request) {
		input := spaceTimeQuery{point: point{Longitude: 103.8, Latitude: 1.2}, Radius: 20000}
		if !readSearch(w, r, &input) {
			return
		}
		if input.StartAt == nil || input.EndAt == nil || !input.StartAt.Before(*input.EndAt) ||
			!validCenter(input.Longitude, input.Latitude) || input.Radius < 0 {
			writeError(w, http.StatusBadRequest, "provide start_at before end_at, valid coordinates, and a nonnegative radius_meters")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		rows, err := queryTimedPositions(ctx, pool, spaceTimeSQL("vessel_positions"), *input.StartAt, *input.EndAt,
			geographyPoint(input.point), input.Radius, sampleLimit)
		writeExperiment(w, ctx, "spatiotemporal search", struct {
			Rows  []timedPosition `json:"rows"`
			Limit int             `json:"limit"`
		}{Rows: rows, Limit: sampleLimit}, err)
	})
	mux.HandleFunc("POST /api/spatiotemporal", func(w http.ResponseWriter, r *http.Request) {
		input := spaceTimeSearch{point: point{Longitude: 103.8, Latitude: 1.2}, Radii: []float64{500, 5000, 20000}}
		if !readSearch(w, r, &input) {
			return
		}
		if !validCenter(input.Longitude, input.Latitude) || !validRadii(input.Radii) {
			writeError(w, http.StatusBadRequest, "provide valid longitude and latitude and one to four distinct nonnegative radii_meters")
			return
		}
		if input.StartAt != nil && input.StartAt.Add(720*time.Hour).Year() > 9999 {
			writeError(w, http.StatusBadRequest, "the 30-day window must end within year 9999")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
		defer cancel()
		output, err := benchmarkSpaceTime(ctx, pool, input)
		if errors.Is(err, errEmptyVesselPositions) {
			writeError(w, http.StatusConflict, errEmptyVesselPositions.Error())
			return
		}
		writeExperiment(w, ctx, "spatiotemporal benchmark", output, err)
	})
	mux.HandleFunc("POST /api/nearest-neighbors", func(w http.ResponseWriter, r *http.Request) {
		input := nearestSearch{point: point{Longitude: 72.85, Latitude: 18.95}, K: 10}
		if !readSearch(w, r, &input) {
			return
		}
		if !validCenter(input.Longitude, input.Latitude) {
			writeError(w, http.StatusBadRequest, "longitude must be within [-180, 180] and latitude within [-90, 90]")
			return
		}
		if input.K < 1 || input.K > 1000 {
			writeError(w, http.StatusBadRequest, "k must be between 1 and 1000")
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
		defer cancel()
		output, err := compareNeighbors(ctx, pool, input)
		writeExperiment(w, ctx, "nearest neighbors", output, err)
	})
	mux.HandleFunc("POST /api/experiments", func(w http.ResponseWriter, r *http.Request) {
		input := search{Longitude: 72.85, Latitude: 18.95, RadiusMeters: 20_000}
		if !readSearch(w, r, &input) {
			return
		}
		if input.Strategy != "A" && input.Strategy != "B" && input.Strategy != "C" {
			writeError(w, http.StatusBadRequest, "strategy must be A, B or C")
			return
		}
		if !validCenter(input.Longitude, input.Latitude) || input.RadiusMeters < 0 {
			writeError(w, http.StatusBadRequest, "longitude must be within [-180, 180], latitude within [-90, 90], and radius_meters nonnegative")
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
		defer cancel()
		output, err := run(ctx, pool, input)
		writeExperiment(w, ctx, "radius strategy "+input.Strategy, output, err)
	})
	return mux
}

func validCenter(longitude, latitude float64) bool {
	return longitude >= -180 && longitude <= 180 && latitude >= -90 && latitude <= 90
}

func validRadii(radii []float64) bool {
	if len(radii) == 0 || len(radii) > 4 {
		return false
	}
	for i, radius := range radii {
		if radius < 0 || slices.Contains(radii[:i], radius) {
			return false
		}
	}
	return true
}

func readSearch(w http.ResponseWriter, r *http.Request, input any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(input); err != nil {
		writeError(w, http.StatusBadRequest, "invalid experiment parameters: "+err.Error())
		return false
	}
	if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		writeError(w, http.StatusBadRequest, "expected a single JSON object")
		return false
	}
	return true
}

func writeExperiment(w http.ResponseWriter, ctx context.Context, name string, output any, err error) {
	if err == nil {
		writeJSON(w, http.StatusOK, output)
		return
	}
	log.Printf("%s: %v", name, err)
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		writeError(w, http.StatusGatewayTimeout, "experiment timed out")
		return
	}
	writeError(w, http.StatusInternalServerError, "experiment failed. Check the API log for details.")
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		log.Printf("write experiment response: %v", err)
	}
}
