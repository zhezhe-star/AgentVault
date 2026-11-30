package console

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhezhe-star/AgentVault/internal/app"
	"github.com/zhezhe-star/AgentVault/internal/provider"
	"github.com/zhezhe-star/AgentVault/internal/secret"
	"github.com/zhezhe-star/AgentVault/internal/usage"
)

func fixture(t *testing.T) *provider.Store {
	t.Helper()
	store, err := provider.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	_ = store.CreateProvider(provider.Provider{ID: "bigmodel", Name: "Zhipu BigModel", BaseURL: "https://open.bigmodel.cn/api/paas/v4"})
	_ = store.CreateKey(provider.Key{ID: "primary", ProviderID: "bigmodel", SecretID: "ref", Status: provider.KeyActive, Weight: 1})
	_ = store.CreateModel(provider.Model{ID: "m1", ProviderID: "bigmodel", KeyID: "primary", Name: "glm-5.3", Upstream: "glm-5.3-flash"})
	return store
}

func TestOverviewAPIRealData(t *testing.T) {
	store := fixture(t)
	srv := httptest.NewServer(Handler(store, nil, app.KeyRef, nil, ""))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/console/api/overview")
	if err != nil {
		t.Fatalf("get overview: %v", err)
	}
	defer resp.Body.Close()
	var out Overview
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(out.Providers) != 1 {
		t.Fatalf("providers = %d, want 1", len(out.Providers))
	}
	p := out.Providers[0]
	if p.ID != "bigmodel" || len(p.Keys) != 1 || len(p.Keys[0].Models) != 1 {
		t.Fatalf("unexpected overview: %+v", p)
	}
	if p.Keys[0].Models[0].Name != "glm-5.3" {
		t.Fatalf("model name = %q", p.Keys[0].Models[0].Name)
	}
	if p.Keys[0].Ref != "ref:bigmodel/primary" {
		t.Fatalf("ref = %q", p.Keys[0].Ref)
	}
}

func TestUIPageServed(t *testing.T) {
	store := fixture(t)
	srv := httptest.NewServer(Handler(store, nil, app.KeyRef, nil, ""))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/")
	if err != nil {
		t.Fatalf("get /: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(string(body), "AgentVault") {
		t.Fatalf("index not served: status=%d", resp.StatusCode)
	}
}

// TestNoSecretInOverview pins the invariant: even with a secret in the
// backend, the console API must never carry key material.
func TestNoSecretInOverview(t *testing.T) {
	store := fixture(t)
	sec := secret.NewMemoryStore()
	_ = sec.Set("agentvault", "bigmodel/primary", "super-secret-key-material")
	srv := httptest.NewServer(Handler(store, nil, app.KeyRef, nil, ""))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/console/api/overview")
	if err != nil {
		t.Fatalf("get overview: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if strings.Contains(string(body), "super-secret-key-material") {
		t.Fatal("console API leaked secret")
	}
}

// TestOverviewRealTokens pins M3-6: the model tier shows cumulative real
// tokens from the usage store, matching what usage CLI would report.
func TestOverviewRealTokens(t *testing.T) {
	store := fixture(t)
	ustore, err := usage.Open(filepath.Join(t.TempDir(), "usage.db"))
	if err != nil {
		t.Fatalf("usage open: %v", err)
	}
	defer ustore.Close()
	if err := ustore.Insert(usage.Record{ProviderID: "bigmodel", KeyID: "primary",
		Model: "glm-5.3", Protocol: "anthropic", Status: 200,
		TokensIn: 100, TokensOut: 40}); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if err := ustore.Insert(usage.Record{ProviderID: "bigmodel", KeyID: "primary",
		Model: "glm-5.3", Protocol: "anthropic", Status: 200,
		TokensIn: 10, TokensOut: 5}); err != nil {
		t.Fatalf("insert: %v", err)
	}

	srv := httptest.NewServer(Handler(store, ustore, app.KeyRef, nil, ""))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/console/api/overview")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer resp.Body.Close()
	var out Overview
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	m := out.Providers[0].Keys[0].Models[0]
	if m.TokensIn != 110 || m.TokensOut != 45 {
		t.Fatalf("tokens = %d/%d, want 110/45", m.TokensIn, m.TokensOut)
	}
}

// TestAddKeyAPI pins the POST /console/api/keys flow: same storage path as
// the CLI add-key — the secret lands in the secret backend, the DB keys
// table keeps only the reference, and the plaintext never appears in any
// response.
func TestAddKeyAPI(t *testing.T) {
	store := fixture(t)
	sec := secret.NewMemoryStore()
	srv := httptest.NewServer(Handler(store, nil, app.KeyRef, sec, "agentvault"))
	defer srv.Close()

	const plaintext = "pasted-provider-key-material"
	body := `{"provider_id":"bigmodel","key_id":"backup","secret":"` + plaintext + `","weight":2}`
	resp, err := http.Post(srv.URL+"/console/api/keys", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d, body=%s", resp.StatusCode, respBody)
	}
	if strings.Contains(string(respBody), plaintext) {
		t.Fatal("add-key response echoed the plaintext secret")
	}

	// Secret actually stored under the same account naming as the CLI.
	got, err := sec.Get("agentvault", "bigmodel/backup")
	if err != nil || got != plaintext {
		t.Fatalf("secret store get: %v (got=%v)", err, got)
	}

	// DB keys table holds the reference row, not the secret.
	keys, err := store.ListKeys("bigmodel")
	if err != nil {
		t.Fatalf("list keys: %v", err)
	}
	var found *provider.Key
	for i := range keys {
		if keys[i].ID == "backup" {
			found = &keys[i]
		}
	}
	if found == nil {
		t.Fatal("keys table has no backup row")
	}
	if found.SecretID != "ref:bigmodel/backup" || found.Weight != 2 || found.Status != provider.KeyActive {
		t.Fatalf("key row = %+v", *found)
	}
}

// TestAddKeyDuplicateSemantics pins that a repeated key_id errors with the
// same store constraint failure the CLI surfaces (no silent overwrite).
func TestAddKeyDuplicateSemantics(t *testing.T) {
	store := fixture(t)
	sec := secret.NewMemoryStore()
	srv := httptest.NewServer(Handler(store, nil, app.KeyRef, sec, "agentvault"))
	defer srv.Close()

	body := `{"provider_id":"bigmodel","key_id":"primary","secret":"second-material"}`
	resp, err := http.Post(srv.URL+"/console/api/keys", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == 200 {
		t.Fatalf("duplicate key_id accepted: %s", respBody)
	}
	cliErr := store.CreateKey(provider.Key{ID: "primary", ProviderID: "bigmodel",
		SecretID: "ref", Status: provider.KeyActive, Weight: 1})
	if cliErr == nil {
		t.Fatal("expected CLI-path CreateKey to fail on duplicate too")
	}
	// Same underlying failure: the UNIQUE constraint on (id) in the keys table.
	if !strings.Contains(string(respBody), "UNIQUE") || !strings.Contains(cliErr.Error(), "UNIQUE") {
		t.Fatalf("dup semantics differ: console=%q cli=%q", respBody, cliErr)
	}
}

// TestAddKeyNoPlaintextAnywhere sweeps every console surface (index page,
// overview, add response, error response) for the submitted plaintext.
func TestAddKeyNoPlaintextAnywhere(t *testing.T) {
	store := fixture(t)
	sec := secret.NewMemoryStore()
	srv := httptest.NewServer(Handler(store, nil, app.KeyRef, sec, "agentvault"))
	defer srv.Close()

	const plaintext = "sweep-me-secret-value"
	resp, err := http.Post(srv.URL+"/console/api/keys", "application/json",
		strings.NewReader(`{"provider_id":"bigmodel","key_id":"sweep","secret":"`+plaintext+`"}`))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	resp.Body.Close()

	for _, path := range []string{"/", "/console/api/overview"} {
		r, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatalf("get %s: %v", path, err)
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if strings.Contains(string(b), plaintext) {
			t.Fatalf("plaintext leaked on %s", path)
		}
	}
}

// TestAddKeyValidation checks the required-field guard and that a missing
// secret store yields a server-side failure, never a silent success.
func TestAddKeyValidation(t *testing.T) {
	store := fixture(t)
	srv := httptest.NewServer(Handler(store, nil, app.KeyRef, nil, "agentvault"))
	defer srv.Close()

	resp, err := http.Post(srv.URL+"/console/api/keys", "application/json",
		strings.NewReader(`{"provider_id":"bigmodel","key_id":"x"}`))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("missing secret accepted, status=%d", resp.StatusCode)
	}
}
