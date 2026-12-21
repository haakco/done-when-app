package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/haakco/done-when-app/server/internal/items"
	"github.com/haakco/done-when-app/server/migrations"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "import error: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	bundlePath := flag.String("bundle", "-", "Path to JSON ExportBundle file, or '-' for stdin")
	dbURL := flag.String("database-url", "", "PostgreSQL connection URL (falls back to DATABASE_URL env)")
	applyMigrations := flag.Bool("migrate", false, "Apply embedded schema migrations before importing")
	flag.Parse()

	dsn := *dbURL
	if dsn == "" {
		dsn = os.Getenv("DATABASE_URL")
	}
	if dsn == "" {
		return fmt.Errorf("DATABASE_URL or --database-url is required")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return fmt.Errorf("connect postgres: %w", err)
	}
	defer pool.Close()

	if err := pool.Ping(ctx); err != nil {
		return fmt.Errorf("ping postgres: %w", err)
	}
	if *applyMigrations {
		if _, err := migrations.Apply(ctx, pool, time.Now().UTC()); err != nil {
			return fmt.Errorf("apply migrations: %w", err)
		}
	}

	summary, err := RunImportFile(ctx, items.NewStore(pool), *bundlePath)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(summary)
}
