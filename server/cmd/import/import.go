package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/haakco/done-when-app/server/internal/items"
)

// RunImport decodes a JSON ExportBundle from src and imports it idempotently into store.
func RunImport(ctx context.Context, store *items.Store, src io.Reader) (items.ImportSummary, error) {
	var bundle items.ExportBundle
	dec := json.NewDecoder(src)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&bundle); err != nil {
		return items.ImportSummary{}, fmt.Errorf("decode export bundle: %w", err)
	}
	return store.ImportBundle(ctx, bundle)
}

// RunImportFile opens bundlePath (or stdin when "-") and runs RunImport.
func RunImportFile(ctx context.Context, store *items.Store, bundlePath string) (items.ImportSummary, error) {
	if bundlePath == "" || bundlePath == "-" {
		return RunImport(ctx, store, os.Stdin)
	}
	f, err := os.Open(bundlePath)
	if err != nil {
		return items.ImportSummary{}, fmt.Errorf("open bundle %q: %w", bundlePath, err)
	}
	defer func() { _ = f.Close() }()
	return RunImport(ctx, store, f)
}
