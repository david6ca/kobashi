package bridge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Uses a disposable Codex home, an empty working directory and an ephemeral bridge.
func TestLiveCodexChatRoundTrip(t *testing.T) {
	id := os.Getenv("KOBASHI_TEST_CHAT_MODEL")
	if id == "" {
		t.Skip("opt in with an account session and chat-only model")
	}
	b, err := os.ReadFile(os.Getenv("KOBASHI_TEST_COPILOT_SESSION"))
	var s session
	if err != nil || json.Unmarshal(b, &s) != nil || s.Token == "" {
		t.Fatal("missing account")
	}
	client := newHTTPClient()
	defer client.CloseIdleConnections()
	a := testApp(t, client.Transport.RoundTrip)
	a.state = session{Token: s.Token, Codex: true}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	raw, err := a.discover(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	var model object
	for _, m := range raw {
		if m["id"] == id && chatOnly(m) {
			model = m
			break
		}
	}
	if model == nil {
		t.Fatal("missing chat-only model")
	}
	a.models.latest[id] = modelEntry{Model: model}
	a.models.sessionStarted = true
	srv := httptest.NewServer(http.HandlerFunc(a.codex))
	defer srv.Close()
	home, work := t.TempDir(), t.TempDir()
	native, _ := loadNativeCatalog(ctx, a.options.Home)
	catalog := filepath.Join(home, "models.json")
	if err := writeJSON(catalog, buildCatalog(native, []object{model})); err != nil {
		t.Fatal(err)
	}
	cfg := "model_provider = \"testbridge\"\nmodel_catalog_json = " + string(jsonBytes(catalog)) + "\n[model_providers.testbridge]\nname = \"isolated bridge\"\nbase_url = " + string(jsonBytes(srv.URL+"/v1")) + "\nwire_api = \"responses\"\n"
	if err = os.WriteFile(filepath.Join(home, "config.toml"), []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(work, "sample.txt"), []byte("TANGERINE_572"), 0600); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(work, "reply")
	cmd := exec.CommandContext(ctx, "codex", "exec", "--ephemeral", "--skip-git-repo-check", "-s", "read-only", "-m", id, "-o", output, "Use a shell tool to read sample.txt from the current directory and return only the text it contains.")
	cmd.Dir = work
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "CODEX_HOME=" + home, "TMPDIR=" + os.TempDir()}
	log, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("isolated Codex: %v: %.5000s", err, log)
	}
	reply, _ := os.ReadFile(output)
	if !strings.Contains(string(reply), "TANGERINE_572") {
		t.Fatalf("native tool roundtrip failed: %.300s\n%.3000s", reply, log)
	}
}
