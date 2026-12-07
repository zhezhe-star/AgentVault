// Command agentvault-fallback is a deliberately small, dumb DeepSeek
// fallback proxy. It is a separate Go module on purpose: it must never
// import the main agent's packages (no decision layer, no SQLite, no quota
// polling, no pending channel, no concurrency gates). When the auto gateway
// misbehaves, flipping an agent's model config to this port is enough to
// get a working route.
//
// Security posture (this repo's first concern): keys live only in the OS
// keychain and in memory for the life of the process; logs, error responses
// and panics never contain them. Loopback bind only.
package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8789", "listen address (loopback only)")
	defaultModel := flag.String("model", "deepseek-flash", "upstream model substituted for unknown client model names")
	keyService := flag.String("key-service", "agentvault", "keychain service name of the shared credential")
	keyAccount := flag.String("key-account", "deepseek/main", "keychain account name of the shared credential")
	anthropicURL := flag.String("anthropic-url", "https://api.deepseek.com/anthropic", "upstream Anthropic-protocol base URL")
	openaiURL := flag.String("openai-url", "https://api.deepseek.com", "upstream OpenAI-compatible base URL (the handler appends the /v1/... request path)")
	flag.Parse()

	if err := run(*addr, *defaultModel, *keyService, *keyAccount, *anthropicURL, *openaiURL); err != nil {
		log.Fatalf("fallback: %v", err) // error paths never embed the key
	}
}

func run(addr, defaultModel, keyService, keyAccount, anthropicURL, openaiURL string) error {
	if err := loopbackAddrOnly(addr); err != nil {
		return err
	}
	if err := os.MkdirAll(dataDir(), 0o700); err != nil {
		return fmt.Errorf("create data dir: %w", err)
	}

	key, err := loadKey(keyService, keyAccount)
	if err != nil {
		return err
	}

	p := newProxy(defaultModel, anthropicURL, openaiURL, key)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.Handle("/", recoverWrap(p))

	log.Printf("fallback: listening on %s (default model %s)", addr, defaultModel)
	srv := &http.Server{
		Addr:              addr,
		Handler:           requestLog(mux),
		ReadHeaderTimeout: 10 * time.Second,
	}
	return srv.ListenAndServe()
}

func dataDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ".agentvault-fallback"
	}
	return filepath.Join(home, ".config", "agentvault-fallback")
}

// recoverWrap converts a handler panic into a plain 500. The panic value is
// never written out: at minimum it must not leak a secret into a response.
func recoverWrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("fallback: panic recovered on %s %s", r.Method, r.URL.Path)
				http.Error(w, "internal error", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}
