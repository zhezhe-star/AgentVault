package proxy

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhezhe-star/AgentVault/internal/provider"
	"github.com/zhezhe-star/AgentVault/internal/secret"
)

// fixtureKeys registers a provider with the given key ids.
func fixtureKeys(t *testing.T, store *provider.Store, sec secret.Store, keyIDs ...string) {
	t.Helper()
	_ = store.CreateProvider(provider.Provider{ID: "mockprov", Name: "Mock", BaseURL: "http://placeholder"})
	for _, id := range keyIDs {
		_ = store.CreateKey(provider.Key{ID: id, ProviderID: "mockprov", SecretID: "ref", Status: provider.KeyActive, Weight: 1})
		_ = sec.Set("agentvault", "mockprov/"+id, "key-for-"+id)
	}
	_ = store.CreateModel(provider.Model{ID: "m1", ProviderID: "mockprov", KeyID: keyIDs[0], Name: "test-model", Upstream: "test-model"})
}

func TestFailoverOn429(t *testing.T) {
	// Upstream: first call hits key A (429), later calls hit key B (200).
	var callsWithKey atomic.Value // last Authorization header seen
	var aCalls, bCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		callsWithKey.Store(auth)
		switch auth {
		case "Bearer key-for-a":
			aCalls.Add(1)
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprint(w, `{"error":{"message":"rate limited"}}`)
		default:
			bCalls.Add(1)
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{"id":"1","object":"chat.completion","choices":[]}`)
		}
	}))
	defer upstream.Close()

	store, err := provider.Open(t.TempDir() + "/test.db")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer store.Close()
	sec := secret.NewMemoryStore()
	fixtureKeys(t, store, sec, "a", "b")
	// Point the provider at the real mock upstream.
	if err := store.CreateProvider(provider.Provider{ID: "mockprov2", Name: "M2", BaseURL: upstream.URL}); err != nil {
		t.Fatalf("provider2: %v", err)
	}
	_ = store.CreateKey(provider.Key{ID: "a2", ProviderID: "mockprov2", SecretID: "ref", Status: provider.KeyActive, Weight: 5})
	_ = store.CreateKey(provider.Key{ID: "b2", ProviderID: "mockprov2", SecretID: "ref", Status: provider.KeyActive, Weight: 1})
	_ = sec.Set("agentvault", "mockprov2/a2", "key-for-a")
	_ = sec.Set("agentvault", "mockprov2/b2", "key-for-b")
	_ = store.CreateModel(provider.Model{ID: "m2", ProviderID: "mockprov2", KeyID: "a2", Name: "model-2", Upstream: "x"})

	srv := New(store, sec, "agentvault")
	base := startProxy(t, srv)

	resp, err := http.Post(base+"/v1/chat/completions", "application/json",
		strings.NewReader(`{"model":"model-2","messages":[]}`))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 after failover", resp.StatusCode)
	}
	if aCalls.Load() != 1 || bCalls.Load() != 1 {
		t.Fatalf("calls a=%d b=%d, want 1/1 (failover)", aCalls.Load(), bCalls.Load())
	}

	// Key A must now be cooling: subsequent requests go straight to B.
	var before int32 = bCalls.Load()
	for i := 0; i < 3; i++ {
		r2, err := http.Post(base+"/v1/chat/completions", "application/json",
			strings.NewReader(`{"model":"model-2","messages":[]}`))
		if err != nil {
			t.Fatalf("post %d: %v", i, err)
		}
		r2.Body.Close()
		if r2.StatusCode != http.StatusOK {
			t.Fatalf("post %d status = %d", i, r2.StatusCode)
		}
	}
	if aCalls.Load() != 1 {
		t.Fatalf("cooled key A was retried: a=%d", aCalls.Load())
	}
	if bCalls.Load() != before+3 {
		t.Fatalf("b calls = %d, want %d", bCalls.Load(), before+3)
	}
}

func TestAllKeysExhaustedReturns429(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"error":{"message":"rate limited"}}`)
	}))
	defer upstream.Close()

	store, err := provider.Open(t.TempDir() + "/test.db")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer store.Close()
	sec := secret.NewMemoryStore()
	_ = store.CreateProvider(provider.Provider{ID: "p", Name: "P", BaseURL: upstream.URL})
	_ = store.CreateKey(provider.Key{ID: "only", ProviderID: "p", SecretID: "ref", Status: provider.KeyActive, Weight: 1})
	_ = sec.Set("agentvault", "p/only", "k")
	_ = store.CreateModel(provider.Model{ID: "m", ProviderID: "p", KeyID: "only", Name: "solo-model", Upstream: "x"})

	srv := New(store, sec, "agentvault")
	base := startProxy(t, srv)

	resp, err := http.Post(base+"/v1/chat/completions", "application/json",
		strings.NewReader(`{"model":"solo-model","messages":[]}`))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429 relayed", resp.StatusCode)
	}
	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("error body not JSON: %v", err)
	}
}

func TestCooldownExpiryRecoversKey(t *testing.T) {
	store, err := provider.Open(t.TempDir() + "/test.db")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer store.Close()
	r := newRouter(store, 10*time.Millisecond)
	r.breakerOpen = 15 * time.Millisecond // fast breaker for the test // short cooldown for the test
	// Register one active key serving the model so pick has a candidate.
	_ = store.CreateProvider(provider.Provider{ID: "p", Name: "P", BaseURL: "http://x"})
	_ = store.CreateKey(provider.Key{ID: "k", ProviderID: "p", SecretID: "ref", Status: provider.KeyActive, Weight: 1})
	_ = store.CreateModel(provider.Model{ID: "m", ProviderID: "p", KeyID: "k", Name: "model", Upstream: "x"})
	c := candidate{providerID: "p", keyID: "k", baseURL: "http://x"}

	if _, ok := r.pick("model"); !ok {
		t.Fatal("pick failed with empty state")
	}
	r.fail(c)
	if _, ok := r.pick("model"); ok {
		t.Fatal("cooling key was picked")
	}
	if r.coolingCount() != 1 {
		t.Fatalf("coolingCount = %d, want 1", r.coolingCount())
	}
	time.Sleep(20 * time.Millisecond)
	if _, ok := r.pick("model"); !ok {
		t.Fatal("key did not recover after cooldown expiry")
	}
}

// M3-4: consecutive failures trip the breaker; the first pick after the
// open duration is the half-open probe — success closes, failure re-opens.
func TestBreakerTripsAndHalfOpenRecovers(t *testing.T) {
	store, err := provider.Open(t.TempDir() + "/test.db")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer store.Close()
	_ = store.CreateProvider(provider.Provider{ID: "p", Name: "P", BaseURL: "http://127.0.0.1:1"})
	_ = store.CreateKey(provider.Key{ID: "a", ProviderID: "p", SecretID: "ref", Status: provider.KeyActive})
	_ = store.CreateModel(provider.Model{ID: "m", ProviderID: "p", KeyID: "a", Name: "m", Upstream: "m"})

	r := newRouter(store, 10*time.Millisecond)
	r.breakerOpen = 15 * time.Millisecond // fast breaker for the test

	// Trip: 3 consecutive failures on the only key.
	c := candidate{providerID: "p", keyID: "a"}
	for i := 0; i < BreakerThreshold; i++ {
		r.fail(c)
	}
	if r.breakerCount() != 1 {
		t.Fatalf("breaker count = %d, want 1 after %d failures", r.breakerCount(), BreakerThreshold)
	}
	if _, ok := r.pick("m"); ok {
		t.Fatal("open breaker still served traffic")
	}

	// Half-open probe after expiry.
	time.Sleep(15 * time.Millisecond)
	if _, ok := r.pick("m"); !ok {
		t.Fatal("expired breaker should allow a probe")
	}
	// Probe failure re-opens (fails stayed at threshold).
	r.fail(c)
	if r.breakerCount() != 1 {
		t.Fatalf("probe failure should re-open breaker, count=%d", r.breakerCount())
	}

	// Successful probe closes it.
	time.Sleep(15 * time.Millisecond)
	if _, ok := r.pick("m"); !ok {
		t.Fatal("expired breaker should allow probe #2")
	}
	r.success(c)
	if r.breakerCount() != 0 {
		t.Fatalf("successful probe should close breaker, count=%d", r.breakerCount())
	}
	if _, ok := r.pick("m"); !ok {
		t.Fatal("closed breaker should serve normally")
	}
}

// Cooldown grading: a fail with an explicit short cooldown sits out only
// that long, still counts toward the breaker, and retryAfter reports the
// remaining sit-out in whole seconds.
func TestFailShortCooldownGrading(t *testing.T) {
	store, err := provider.Open(t.TempDir() + "/test.db")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer store.Close()
	_ = store.CreateProvider(provider.Provider{ID: "p", Name: "P", BaseURL: "http://x"})
	_ = store.CreateKey(provider.Key{ID: "k", ProviderID: "p", SecretID: "ref", Status: provider.KeyActive, Weight: 1})
	_ = store.CreateModel(provider.Model{ID: "m", ProviderID: "p", KeyID: "k", Name: "model", Upstream: "x"})
	r := newRouter(store, time.Minute) // long default; short comes via option
	c := candidate{providerID: "p", keyID: "k"}

	r.fail(c, withCooldown(DefaultShortCooldown))
	if _, ok := r.pick("model"); ok {
		t.Fatal("cooling key was picked")
	}
	ra, quota := r.retryAfter()
	if quota {
		t.Fatal("short-cooldown failure reported as quota-class")
	}
	if ra <= 0 || ra > DefaultShortCooldown {
		t.Fatalf("retryAfter = %v, want (0, %v] (ceil to seconds)", ra, DefaultShortCooldown)
	}
	// Short failures still escalate: reaching the threshold trips the breaker.
	for i := 1; i < BreakerThreshold; i++ {
		r.fail(c, withCooldown(DefaultShortCooldown))
	}
	if r.breakerCount() != 1 {
		t.Fatalf("breaker count = %d, want 1 after %d short failures", r.breakerCount(), BreakerThreshold)
	}
	if ra2, _ := r.retryAfter(); ra2 > r.breakerOpen {
		t.Fatalf("retryAfter %v exceeds breaker window %v", ra2, r.breakerOpen)
	}

	// retryAfter is 0 when nothing is cooling.
	r2 := newRouter(store, time.Minute)
	if got, quota := r2.retryAfter(); got != 0 || quota {
		t.Fatalf("retryAfter with empty state = (%v, %v), want (0, false)", got, quota)
	}
}

// An unknown model is "known=false"; a known-but-cooling model is
// "known=true" — this is what separates the 404 from the all-cooling 429.
func TestKnownVsCooling(t *testing.T) {
	store, err := provider.Open(t.TempDir() + "/test.db")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer store.Close()
	_ = store.CreateProvider(provider.Provider{ID: "p", Name: "P", BaseURL: "http://x"})
	_ = store.CreateKey(provider.Key{ID: "k", ProviderID: "p", SecretID: "ref", Status: provider.KeyActive, Weight: 1})
	_ = store.CreateModel(provider.Model{ID: "m", ProviderID: "p", KeyID: "k", Name: "model", Upstream: "x"})
	r := newRouter(store, time.Minute)
	c := candidate{providerID: "p", keyID: "k"}

	if r.known("nope") {
		t.Fatal("unknown model reported as known")
	}
	r.fail(c)
	if !r.known("model") {
		t.Fatal("cooling model reported as unknown")
	}
	if _, ok := r.pick("model"); ok {
		t.Fatal("cooling model was picked")
	}
}
