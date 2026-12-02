package bridge

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSyncAndRemoveCopilotCLIProvidersPreservesUserEntries(t *testing.T) {
	home := t.TempDir()
	app, err := New(Options{Home: home})
	if err != nil {
		t.Fatal(err)
	}
	providersPath := filepath.Join(home, ".copilot", "providers.json")

	// Pre-populate with an existing user provider, model, and extra top-level key.
	existing := object{
		"version": 1,
		"providers": []any{
			object{"name": "my-ollama", "type": "openai", "wireApi": "completions", "baseUrl": "http://127.0.0.1:11434/v1"},
			object{"name": "modelbridge", "type": "openai", "wireApi": "completions", "baseUrl": "http://127.0.0.1:18925"},
		},
		"models": []any{
			object{"id": "llama3", "provider": "my-ollama", "maxPromptTokens": 32000},
			object{"id": "stale-model", "provider": "modelbridge"},
		},
	}
	if err := writeJSON(providersPath, existing); err != nil {
		t.Fatal(err)
	}

	discovered := []object{
		{
			"id":                  "gpt-5.4",
			"name":                "GPT-5.4",
			"supported_endpoints": []any{"/chat/completions"},
			"policy":              object{"state": "enabled"},
			"capabilities": object{
				"type": "chat",
				"limits": object{
					"max_context_window_tokens": 272000,
					"max_output_tokens":         128000,
				},
			},
		},
		{
			"id":                  "internal-embedding",
			"name":                "Embedding",
			"supported_endpoints": []any{"/chat/completions"},
			"capabilities":        object{"type": "embeddings"},
		},
	}

	if err := app.syncCopilotCLIProvidersWithModels(discovered); err != nil {
		t.Fatalf("syncCopilotCLIProvidersWithModels failed: %v", err)
	}

	raw, err := os.ReadFile(providersPath)
	if err != nil {
		t.Fatal(err)
	}
	var doc object
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if number(doc["version"]) != 1 {
		t.Fatalf("expected extra top-level key preserved: %#v", doc)
	}
	providers := arr(doc["providers"])
	if len(providers) != 2 {
		t.Fatalf("expected my-ollama + kobashi (legacy modelbridge removed), got %#v", providers)
	}
	var mbProvider object
	for _, item := range providers {
		p := obj(item)
		if str(p["name"]) == "modelbridge" {
			t.Fatalf("legacy modelbridge provider was not cleaned up")
		}
		if str(p["name"]) == copilotCLIProviderName {
			mbProvider = p
		}
	}
	if mbProvider == nil || str(mbProvider["baseUrl"]) != app.CopilotURL() || str(mbProvider["wireApi"]) != "completions" {
		t.Fatalf("unexpected kobashi provider: %#v", mbProvider)
	}
	models := arr(doc["models"])
	if len(models) != 2 {
		t.Fatalf("expected llama3 + gpt-5.4, got %#v", models)
	}
	var gptModel object
	for _, item := range models {
		m := obj(item)
		if str(m["id"]) == "gpt-5.4" {
			gptModel = m
		}
	}
	if gptModel == nil || number(gptModel["maxPromptTokens"]) != 144000 {
		t.Fatalf("expected derived maxPromptTokens=144000 (272000-128000), got %#v", gptModel)
	}

	// Remove should delete only kobashi entries and preserve user entries.
	if err := app.removeCopilotCLIProviders(); err != nil {
		t.Fatalf("removeCopilotCLIProviders failed: %v", err)
	}
	raw, err = os.ReadFile(providersPath)
	if err != nil {
		t.Fatal(err)
	}
	doc = nil
	_ = json.Unmarshal(raw, &doc)
	if len(arr(doc["providers"])) != 1 || str(obj(arr(doc["providers"])[0])["name"]) != "my-ollama" {
		t.Fatalf("expected only my-ollama remaining after remove, got %#v", doc["providers"])
	}
	if len(arr(doc["models"])) != 1 || str(obj(arr(doc["models"])[0])["id"]) != "llama3" {
		t.Fatalf("expected only llama3 remaining after remove, got %#v", doc["models"])
	}
}

func TestValidateCopilotCLIProvidersDocumentRejectsInvalidSchema(t *testing.T) {
	invalidDocs := []struct {
		name string
		doc  object
		want string
	}{
		{
			name: "websockets with completions",
			doc: object{
				"providers": []any{object{"name": "p1", "type": "openai", "wireApi": "completions", "transport": "websockets", "baseUrl": "http://127.0.0.1:18925"}},
				"models":    []any{},
			},
			want: "websockets",
		},
		{
			name: "dangling model provider",
			doc: object{
				"providers": []any{object{"name": "p1", "type": "openai", "wireApi": "completions", "baseUrl": "http://127.0.0.1:18925"}},
				"models":    []any{object{"id": "m1", "provider": "missing"}},
			},
			want: "does not match",
		},
		{
			name: "invalid provider name with slash",
			doc: object{
				"providers": []any{object{"name": "bad/name", "type": "openai", "wireApi": "completions", "baseUrl": "http://127.0.0.1:18925"}},
				"models":    []any{},
			},
			want: "invalid provider name",
		},
		{
			name: "non-integer token limit",
			doc: object{
				"providers": []any{object{"name": "p1", "type": "openai", "wireApi": "completions", "baseUrl": "http://127.0.0.1:18925"}},
				"models":    []any{object{"id": "m1", "provider": "p1", "maxPromptTokens": 12.5}},
			},
			want: "must be an integer",
		},
	}

	for _, tc := range invalidDocs {
		t.Run(tc.name, func(t *testing.T) {
			err := validateCopilotCLIProvidersDocument(tc.doc, "p1")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected error containing %q, got %v", tc.want, err)
			}
		})
	}
}
