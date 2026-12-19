package store

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

const keyPrefix = "cpa_"

// GenerateKey generates a cryptographically random cpa_ downstream API key.
func GenerateKey() (string, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return keyPrefix + base64.RawURLEncoding.EncodeToString(buf), nil
}

// GenerateTokenID creates a short unique token identifier.
func GenerateTokenID() (string, error) {
	buf := make([]byte, 9)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return "tok_" + base64.RawURLEncoding.EncodeToString(buf), nil
}

// HashKey returns "sha256:<hex>" matching cpa-key-policy's hash format for seamless migration.
func HashKey(plain string) (string, error) {
	trimmed := strings.TrimSpace(plain)
	if trimmed == "" {
		return "", errors.New("API key cannot be empty")
	}
	sum := sha256.Sum256([]byte(trimmed))
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// PreviewKey returns a masked representation like "cpa_AbC…xYz1".
func PreviewKey(plain string) string {
	s := strings.TrimSpace(plain)
	if len(s) <= 11 {
		if len(s) <= 4 {
			return "••••"
		}
		return s[:2] + "…" + s[len(s)-2:]
	}
	return s[:7] + "…" + s[len(s)-4:]
}

// ExtractAPIKey extracts the downstream client API key from standard OpenAI,
// Anthropic, and Gemini headers or query parameters.
func ExtractAPIKey(headers http.Header, query url.Values) string {
	if headers != nil {
		if auth := strings.TrimSpace(headers.Get("Authorization")); auth != "" {
			if len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
				if tok := strings.TrimSpace(auth[7:]); tok != "" {
					return tok
				}
			} else {
				return auth
			}
		}
		if key := strings.TrimSpace(headers.Get("x-api-key")); key != "" {
			return key
		}
		if key := strings.TrimSpace(headers.Get("x-goog-api-key")); key != "" {
			return key
		}
	}
	if query != nil {
		if key := strings.TrimSpace(query.Get("key")); key != "" {
			return key
		}
		if key := strings.TrimSpace(query.Get("api_key")); key != "" {
			return key
		}
	}
	return ""
}
