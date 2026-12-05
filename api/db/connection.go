package db

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Open returns a verified connection pool. The caller is responsible for closing it.
func Open(ctx context.Context) (*pgxpool.Pool, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	connectionString := os.Getenv("DATABASE_URL")
	if connectionString == "" {
		local := url.URL{
			Scheme:   "postgres",
			User:     url.UserPassword("geoquery", envOrDefault("POSTGRES_PASSWORD", "geoquery")),
			Host:     net.JoinHostPort("127.0.0.1", envOrDefault("POSTGRES_PORT", "5433")),
			Path:     "/geoquery",
			RawQuery: "sslmode=disable",
		}
		connectionString = local.String()
	}

	pool, err := pgxpool.New(ctx, connectionString)
	if err != nil {
		return nil, fmt.Errorf("configure database connection: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}
	return pool, nil
}

func envOrDefault(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
