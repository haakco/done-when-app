package api_test

import (
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestOpenAPISpecContainsRequiredContracts(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile(filepath.Join("..", "..", "openapi.yaml"))
	if err != nil {
		t.Fatalf("read openapi.yaml: %v", err)
	}
	var doc struct {
		OpenAPI string `yaml:"openapi"`
		Paths   map[string]map[string]struct {
			Parameters []struct {
				Name string `yaml:"name"`
				In   string `yaml:"in"`
				Ref  string `yaml:"$ref"`
			} `yaml:"parameters"`
			Responses map[string]any `yaml:"responses"`
		} `yaml:"paths"`
		Components struct {
			Schemas map[string]struct {
				Properties map[string]any `yaml:"properties"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse openapi.yaml: %v", err)
	}
	if doc.OpenAPI == "" {
		t.Fatal("openapi version missing")
	}

	// F81: share-link rotate endpoint & ?rotate=true query param.
	shareLinkPost, ok := doc.Paths["/api/v1/meeting-runs/{id}/share-link"]["post"]
	if !ok {
		t.Fatal("missing POST /api/v1/meeting-runs/{id}/share-link")
	}
	hasRotateQuery := false
	for _, p := range shareLinkPost.Parameters {
		if p.In == "query" && p.Name == "rotate" {
			hasRotateQuery = true
		}
	}
	if !hasRotateQuery {
		t.Fatal("POST /api/v1/meeting-runs/{id}/share-link missing ?rotate query parameter")
	}
	if _, ok := doc.Paths["/api/v1/meeting-runs/{id}/share-link/rotate"]["post"]; !ok {
		t.Fatal("missing POST /api/v1/meeting-runs/{id}/share-link/rotate")
	}

	// F81: renamedConflictTypes in ClaimResult.
	if _, ok := doc.Components.Schemas["ClaimResult"].Properties["renamedConflictTypes"]; !ok {
		t.Fatal("ClaimResult missing renamedConflictTypes property")
	}

	// F69 & F61: DELETE /api/v1/app/item and DELETE /api/v1/app/item/measurements/{observationUuid}.
	if _, ok := doc.Paths["/api/v1/app/item"]["delete"]; !ok {
		t.Fatal("missing DELETE /api/v1/app/item")
	}
	if _, ok := doc.Paths["/api/v1/app/item/measurements/{observationUuid}"]["delete"]; !ok {
		t.Fatal("missing DELETE /api/v1/app/item/measurements/{observationUuid}")
	}

	// F94 & F100: conflict schemas and optimistic concurrency fields.
	for _, schemaName := range []string{"NoteConflictResponse", "RollCallConflictResponse", "MeetingTypeConflictResponse"} {
		if _, ok := doc.Components.Schemas[schemaName]; !ok {
			t.Fatalf("missing schema %s", schemaName)
		}
	}
	for _, schemaName := range []string{"UpsertNoteRequest", "UpsertRollCallRequest"} {
		if _, ok := doc.Components.Schemas[schemaName].Properties["baseRevision"]; !ok {
			t.Fatalf("%s missing baseRevision", schemaName)
		}
	}
	saveTypeProps := doc.Components.Schemas["SaveMeetingTypeRequest"].Properties
	if _, ok := saveTypeProps["expectedVersion"]; !ok {
		t.Fatal("SaveMeetingTypeRequest missing expectedVersion")
	}
	if _, ok := saveTypeProps["expectedUpdatedAt"]; !ok {
		t.Fatal("SaveMeetingTypeRequest missing expectedUpdatedAt")
	}
}
