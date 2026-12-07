package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// maxBodyBytes caps request bodies. Streaming requests still carry a JSON
// skeleton well under this; anything bigger is refused without buffering.
// 32MB, matching the main proxy's cap: the fallback must not reject
// requests the primary route accepts.
const maxBodyBytes = 32 << 20

// deepseekModelPrefix marks model names that pass through untouched.
const deepseekModelPrefix = "deepseek"

// routeHeader tells the owner which upstream model actually served the
// request, so a fallback deployment is visible in every response.
const routeHeader = "x-agentvault-route"

// ctxKey carries the routed model name from the handler to the request log.
type ctxKey int

// routedModelKey carries a *string the handler fills in with the client's
// model name; the request log reads it after the response.
const routedModelKey ctxKey = iota

// proxy forwards whitelisted paths to DeepSeek with a rebuilt header set.
type proxy struct {
	defaultModel string
	anthropicURL string
	openaiURL    string
	key          string
	client       *http.Client
}

func newProxy(defaultModel, anthropicURL, openaiURL, key string) *proxy {
	return &proxy{
		defaultModel: defaultModel,
		anthropicURL: strings.TrimRight(anthropicURL, "/"),
		openaiURL:    strings.TrimRight(openaiURL, "/"),
		key:          key,
		client: &http.Client{
			// Redirects are not followed: a 3xx would re-issue the request
			// with its Authorization header to whatever Location says. The
			// redirect response itself is relayed to the client, which can
			// decide what to do.
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// ServeHTTP implements the routing table:
//
//	POST /v1/messages          -> Anthropic protocol upstream
//	POST /v1/chat/completions  -> OpenAI-compatible upstream
//	POST /v1/responses         -> OpenAI-compatible upstream
func (p *proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var base string
	switch r.URL.Path {
	case "/v1/messages":
		base = p.anthropicURL
	case "/v1/chat/completions", "/v1/responses":
		base = p.openaiURL
	default:
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err != nil {
		http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		return
	}

	clientModel, err := modelFrom(body)
	if err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	upstreamModel := clientModel
	outBody := body
	if !isDeepSeekModel(clientModel) {
		// Client still points at the auto gateway or another provider:
		// substitute the configured default so flipping only the base URL
		// (or only the model name) is enough to land here.
		upstreamModel = p.defaultModel
		if outBody, err = rewriteModel(body, upstreamModel); err != nil {
			http.Error(w, "invalid JSON body", http.StatusBadRequest)
			return
		}
	}
	if slot := routedModelSlot(r); slot != nil {
		*slot = clientModel
	}

	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, base+r.URL.Path, bytes.NewReader(outBody))
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	// Header allowlist: only what the upstream protocol needs. Everything
	// the client sent is dropped, so a client-set Authorization or
	// anthropic-version can never race or leak ours.
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if base == p.anthropicURL {
		req.Header.Set("x-api-key", p.key)
		req.Header.Set("anthropic-version", "2023-06-01")
	} else {
		req.Header.Set("Authorization", "Bearer "+p.key)
	}

	resp, err := p.client.Do(req)
	if err != nil {
		// ctx cancellation is the client hanging up; not an upstream fault.
		if r.Context().Err() != nil {
			return
		}
		http.Error(w, "upstream unreachable", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	copyHeader(w.Header(), resp.Header)
	w.Header().Set(routeHeader, "fallback/deepseek/"+upstreamModel)
	w.WriteHeader(resp.StatusCode)

	flusher, _ := w.(http.Flusher)
	buf := make([]byte, 32*1024)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			// Timely flush keeps SSE events streaming instead of buffered.
			if flusher != nil {
				flusher.Flush()
			}
		}
		if rerr != nil {
			return
		}
	}
}

// routedModelSlot returns the log slot installed by requestLog, or nil when
// the proxy runs unwrapped (direct httptest against the handler).
func routedModelSlot(r *http.Request) *string {
	slot, _ := r.Context().Value(routedModelKey).(*string)
	return slot
}

// isDeepSeekModel reports whether the model name belongs to DeepSeek and
// should be relayed as-is.
func isDeepSeekModel(model string) bool {
	return model == deepseekModelPrefix || strings.HasPrefix(model, deepseekModelPrefix+"-")
}

// modelFrom extracts the "model" field from a JSON request body. An absent
// field is not an error here: the rewrite path supplies a default.
func modelFrom(body []byte) (string, error) {
	var probe struct {
		Model *string `json:"model"`
	}
	if err := json.Unmarshal(body, &probe); err != nil {
		return "", err
	}
	if probe.Model == nil {
		return "", nil
	}
	return *probe.Model, nil
}

// rewriteModel replaces the "model" field, preserving the rest of the body.
func rewriteModel(body []byte, model string) ([]byte, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(body, &obj); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(model)
	if err != nil {
		return nil, err
	}
	obj["model"] = raw
	return json.Marshal(obj)
}

func copyHeader(dst, src http.Header) {
	for k, vv := range src {
		for _, v := range vv {
			dst.Add(k, v)
		}
	}
}

// requestLog records per-request metadata only: method, path, status,
// duration, client model name. Bodies and headers are structurally absent
// from the log call — there is nothing to redact, so no key can leak here.
func requestLogWithOutput(next http.Handler, out io.Writer) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		slot := new(string)
		r = r.WithContext(context.WithValue(r.Context(), routedModelKey, slot))
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sw, r)
		model := *slot
		fmt.Fprintf(out, "%s %s %d %s model=%s\n",
			r.Method, r.URL.Path, sw.status,
			time.Since(start).Round(time.Millisecond), model)
	})
}

func requestLog(next http.Handler) http.Handler {
	return requestLogWithOutput(next, os.Stderr)
}

// statusWriter captures the response status for the request log and lets
// streaming handlers flush SSE bytes immediately.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
