package main

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// The main agent stores keys via zalando/go-keyring, which on macOS shells
// out to /usr/bin/security with service = "agentvault" and account =
// "<provider>/<key-id>". This module reads the exact same entry — no second
// copy of the key is created — and reproduces go-keyring's value encoding
// instead of importing the main module. The secret never touches disk here.
//
// The security binary prints the password to stdout; error output is not
// logged upstream of this function.

const (
	encodingPrefix       = "go-keyring-encoded:"
	base64EncodingPrefix = "go-keyring-base64:"
)

// errKeyNotFound is the miss; errKeyFailed covers every other failure.
var errKeyNotFound = errors.New("keychain entry not found")

// loadKey reads the shared credential from the OS keychain. On non-darwin
// platforms this binary has no keychain path and fails fast; the fallback
// route is a macOS-local convenience.
func loadKey(service, account string) (string, error) {
	out, err := exec.Command("/usr/bin/security",
		"find-generic-password", "-s", service, "-wa", account).CombinedOutput()
	if err != nil {
		if strings.Contains(err.Error(), "exit status 44") ||
			strings.Contains(string(out), "could not be found") {
			return "", fmt.Errorf("fallback: %w (service=%s account=%s)", errKeyNotFound, service, account)
		}
		return "", fmt.Errorf("fallback: read keychain: %w", err)
	}
	v := strings.TrimSpace(string(out))
	switch {
	case strings.HasPrefix(v, encodingPrefix):
		dec, err := hex.DecodeString(v[len(encodingPrefix):])
		if err != nil {
			return "", fmt.Errorf("fallback: decode keychain value: %w", err)
		}
		return string(dec), nil
	case strings.HasPrefix(v, base64EncodingPrefix):
		dec, err := base64.StdEncoding.DecodeString(v[len(base64EncodingPrefix):])
		if err != nil {
			return "", fmt.Errorf("fallback: decode keychain value: %w", err)
		}
		return string(dec), nil
	}
	return v, nil
}
