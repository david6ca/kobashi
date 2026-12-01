package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func assertVendorModelsPublished(t *testing.T, a *App, ids []string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	a.models.setAccount(a.snapshot().Token)
	if err := a.models.beginRound(ctx, true); err != nil {
		t.Fatal(err)
	}
	a.models.wg.Wait()
	visible := map[string]bool{}
	for _, model := range a.models.visible() {
		visible[str(model["id"])] = true
	}
	a.models.mu.Lock()
	for _, id := range ids {
		if record := a.models.records[id]; record != nil {
			t.Logf("%s validation: state=%s reason=%v constraints=%v", id, record.State, record.Reason, record.Constraints)
		}
	}
	a.models.mu.Unlock()
	for _, id := range ids {
		if !visible[id] {
			t.Errorf("compatible model %s missing from validated catalog", id)
		}
	}
	if t.Failed() {
		return
	}
	w := httptest.NewRecorder()
	a.codex(w, copilotRequest("GET", "/v1/models", ""))
	var api object
	if json.Unmarshal(w.Body.Bytes(), &api) != nil || w.Code != 200 {
		t.Fatal("invalid Codex model directory")
	}
	directory := map[string]bool{}
	for _, item := range arr(api["data"]) {
		directory[str(obj(item)["id"])] = true
	}
	data, err := os.ReadFile(a.path("codex-model-catalog.json"))
	var catalog object
	if err != nil || json.Unmarshal(data, &catalog) != nil {
		t.Fatal("Codex picker catalog was not written", err)
	}
	picker := map[string]bool{}
	for _, item := range arr(catalog["models"]) {
		picker[str(obj(item)["slug"])] = true
	}
	for _, id := range ids {
		if !directory[id] || !picker[id] {
			t.Errorf("verified model %s missing from API or Codex picker file", id)
		}
	}
}

func TestCodexPublishesValidatedGrokAndMAI(t *testing.T) {
	models := []object{compatibleModel("grok-4.7"), compatibleModel("mai-code-2")}
	models[0]["vendor"], models[1]["vendor"] = "xAI", "Microsoft"
	a := testApp(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/models" {
			return response(200, object{"data": models}), nil
		}
		if r.URL.Path == "/v1/responses" {
			return successfulProbe(), nil
		}
		return accountTestTransport(r)
	})
	a.options.NativeCatalog = func(context.Context, string) ([]object, error) { return nil, nil }
	a.state = session{Token: "vendor-test-account", Codex: true}
	assertVendorModelsPublished(t, a, []string{"grok-4.7", "mai-code-2"})
}

func TestLiveCodexVendorModels(t *testing.T) {
	path := os.Getenv("KOBASHI_TEST_COPILOT_SESSION")
	selection := os.Getenv("KOBASHI_TEST_CODEX_VENDOR_MODELS")
	if path == "" || selection == "" {
		t.Skip("opt in with an existing session path and explicit vendor model IDs")
	}
	data, err := os.ReadFile(path)
	var account session
	if err != nil || json.Unmarshal(data, &account) != nil || account.Token == "" {
		t.Fatal("existing account session unavailable")
	}
	ids := strings.Split(selection, ",")
	wanted := map[string]bool{}
	for _, id := range ids {
		wanted[id] = true
	}
	upstream := newHTTPClient()
	defer upstream.CloseIdleConnections()
	var mu sync.Mutex
	problems := map[string]string{}
	a := testApp(t, func(r *http.Request) (*http.Response, error) {
		result, err := upstream.Transport.RoundTrip(r)
		if err != nil {
			return nil, err
		}
		if r.URL.Path == "/models" {
			data, err := readResponse(result, 4<<20)
			if err != nil {
				return nil, err
			}
			var catalog struct {
				Data []object `json:"data"`
			}
			if err := json.Unmarshal(data, &catalog); err != nil {
				return nil, err
			}
			models := []object{}
			for _, model := range catalog.Data {
				if wanted[str(model["id"])] {
					models = append(models, model)
				}
			}
			if len(models) != len(wanted) {
				return nil, fmt.Errorf("requested vendor models are missing from the account catalog")
			}
			return response(result.StatusCode, object{"data": models}), nil
		}
		if result.StatusCode >= 400 && r.URL.Path == "/v1/responses" {
			data, err := readResponse(result, 512<<10)
			if err != nil {
				return nil, err
			}
			var problem object
			_ = json.Unmarshal(data, &problem)
			mu.Lock()
			problems[str(parseError(problem)["code"])] = str(parseError(problem)["message"])
			mu.Unlock()
			result.Body = io.NopCloser(strings.NewReader(string(data)))
		}
		return result, nil
	})
	a.state = session{Token: account.Token, Codex: true}
	assertVendorModelsPublished(t, a, ids)
	if t.Failed() {
		mu.Lock()
		defer mu.Unlock()
		for code, message := range problems {
			t.Logf("provider validation response: %s %s", code, message)
		}
	}
}
