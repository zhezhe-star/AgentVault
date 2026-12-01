package proxy

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zhezhe-star/AgentVault/internal/usage"
)

// classifyRateLimit unit coverage: quota/threshold markers (generic wording
// and the provisional Zhipu codes) select the quota class; anything else is
// concurrency. An upstream Retry-After rides along with whichever class the
// body indicates.
func TestClassifyRateLimit(t *testing.T) {
	tests := []struct {
		name   string
		header string
		body   string
		quota  bool
		ra     time.Duration
	}{
		{"plain concurrency", "", `{"error":{"message":"rate limited"}}`, false, 0},
		{"quota wording", "", `{"error":{"message":"insufficient quota"}}`, true, 0},
		{"zhipu 1302", "", `{"error":{"code":"1302"}}`, true, 0},
		{"zhipu 1305", "", `{"error":{"code":"1305"}}`, true, 0},
		{"threshold wording", "", `{"error":{"message":"account threshold reached"}}`, true, 0},
		{"quota with retry-after", "120", `{"error":{"code":"1302"}}`, true, 120 * time.Second},
		{"concurrency with retry-after", "3", `{"error":{"message":"slow down"}}`, false, 3 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := &http.Response{Header: http.Header{}}
			if tt.header != "" {
				resp.Header.Set("Retry-After", tt.header)
			}
			quota, ra := classifyRateLimit(resp, []byte(tt.body))
			if quota != tt.quota || ra != tt.ra {
				t.Fatalf("classifyRateLimit = (%v, %v), want (%v, %v)", quota, ra, tt.quota, tt.ra)
			}
		})
	}
}

// A quota-coded 429 (no Retry-After): the key sits out the quota cooldown,
// the truncated upstream body is persisted with key/model for calibration,
// and the synthesized all-cooling answer names the quota window without
// echoing the upstream body.
// pad600 pushes the test body past the 512-byte truncation window.
const pad600 = "xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"

func TestQuota429BodyPersistedAndNotEchoed(t *testing.T) {
	const upstreamBody = `{"error":{"code":"1302","message":"concurrency limited, please retry"}}` + pad600
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(upstreamBody))
	}))
	defer upstream.Close()
	srv, ustore := soloFixture(t, upstream.URL)
	base := startProxy(t, srv)

	resp := postChat(t, base, "test-model")
	resp.Body.Close()

	// Cooldown tiering: quota class, longer than the concurrency short one.
	ra, quota := srv.router.retryAfter()
	if !quota || ra <= DefaultShortCooldown || ra > DefaultQuotaCooldown {
		t.Fatalf("retryAfter = (%v, %v), want quota-class within (short, %v]", ra, quota, DefaultQuotaCooldown)
	}

	// The upstream body is persisted (truncated to 512 bytes) with key/model.
	recs, err := ustore.Query(100)
	if err != nil {
		t.Fatalf("usage query: %v", err)
	}
	var withBody *usage.Record
	for i, r := range recs {
		if r.Status == http.StatusTooManyRequests && r.KeyID == "k1" && r.UpstreamBody != "" {
			withBody = &recs[i]
			break
		}
	}
	if withBody == nil {
		t.Fatalf("no per-key 429 usage record; records: %+v", recs)
	}
	if !strings.Contains(withBody.UpstreamBody, "1302") {
		t.Fatalf("upstream_body = %q, want the recorded upstream body", withBody.UpstreamBody)
	}
	if withBody.UpstreamBody != usage.TruncateBody([]byte(upstreamBody)) {
		t.Fatalf("upstream_body not the 512-byte prefix of the upstream body: %q", withBody.UpstreamBody)
	}

	// Second request: all keys cooling → the synthesized answer distinguishes
	// the quota window and does NOT carry the upstream body.
	resp2 := postChat(t, base, "test-model")
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("all-cooling status = %d, want 429", resp2.StatusCode)
	}
	if resp2.Header.Get("Retry-After") == "" {
		t.Fatal("missing Retry-After header")
	}
	buf := make([]byte, 4096)
	n, _ := resp2.Body.Read(buf)
	clientBody := string(buf[:n])
	if !strings.Contains(clientBody, "额度窗口") {
		t.Fatalf("client message = %q, want the quota-window wording", clientBody)
	}
	if strings.Contains(clientBody, "1302") || strings.Contains(clientBody, "xxxxx") {
		t.Fatalf("client message leaks upstream body: %q", clientBody)
	}
}

// Concurrency-class 429 keeps the short cooldown and its client message
// says concurrency throttling, not a quota window.
func TestConcurrency429ClientMessage(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
	}))
	defer upstream.Close()
	srv, _ := soloFixture(t, upstream.URL)
	base := startProxy(t, srv)

	resp := postChat(t, base, "test-model")
	resp.Body.Close()
	srv.router.mu.Lock()
	srv.router.cooldown = time.Millisecond
	srv.router.mu.Unlock()

	// Exhaust the key quickly so the next request takes the all-cooling path
	// while a short cooldown is in effect.
	for i := 0; i < BreakerThreshold; i++ {
		r := postChat(t, base, "test-model")
		r.Body.Close()
		time.Sleep(2 * time.Millisecond)
	}
	srv.router.mu.Lock()
	srv.router.fails = map[string]int{} // keep it a plain cooldown, not a breaker
	srv.router.mu.Unlock()
	resp2 := postChat(t, base, "test-model")
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", resp2.StatusCode)
	}
	buf := make([]byte, 4096)
	n, _ := resp2.Body.Read(buf)
	msg := string(buf[:n])
	if !strings.Contains(msg, "并发限流") || strings.Contains(msg, "额度") {
		t.Fatalf("client message = %q, want the concurrency wording", msg)
	}
}
