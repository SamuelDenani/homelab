// Package session issues and verifies the portal's session cookie.
//
// The token is stateless and signed, never stored: it survives a portal
// restart and costs no memory. The price is that a specific session cannot be
// killed before it expires, which the per-user session_epoch buys back —
// bumping it invalidates every token that user holds.
//
// The payload carries identity only. Roles are resolved fresh from the view on
// every request, so revoking access takes effect on the next request instead of
// the next login.
package session

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	ErrExpired  = errors.New("sessao expirada")
	ErrTampered = errors.New("assinatura invalida")
)

const minKeyLen = 32

type Manager struct {
	Key []byte
	TTL time.Duration
	Now func() time.Time
}

func NewManager(key []byte, ttl time.Duration) *Manager {
	return &Manager{Key: key, TTL: ttl, Now: time.Now}
}

type payload struct {
	U string `json:"u"`
	E int    `json:"e"`
	X int64  `json:"x"`
}

func (m *Manager) sign(b []byte) string {
	mac := hmac.New(sha256.New, m.Key)
	mac.Write(b)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (m *Manager) Issue(user string, epoch int) (string, error) {
	if len(m.Key) < minKeyLen {
		return "", fmt.Errorf("chave de sessao tem %d bytes, o minimo e %d", len(m.Key), minKeyLen)
	}
	b, err := json.Marshal(payload{U: user, E: epoch, X: m.Now().Add(m.TTL).Unix()})
	if err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding.EncodeToString(b)
	return enc + "." + m.sign([]byte(enc)), nil
}

func (m *Manager) Verify(token string) (string, int, error) {
	// Same guard as Issue: a key below the minimum is trivially forgeable, so
	// a Manager misconfigured this way must authenticate nobody, not just
	// refuse to mint new tokens. Fail closed here too.
	if len(m.Key) < minKeyLen {
		return "", 0, ErrTampered
	}
	enc, sig, ok := strings.Cut(token, ".")
	if !ok || enc == "" || sig == "" {
		return "", 0, ErrTampered
	}
	// Constant time: a byte-by-byte comparison would leak the signature one
	// character at a time to anyone able to measure the response.
	if !hmac.Equal([]byte(sig), []byte(m.sign([]byte(enc)))) {
		return "", 0, ErrTampered
	}
	raw, err := base64.RawURLEncoding.DecodeString(enc)
	if err != nil {
		return "", 0, ErrTampered
	}
	var p payload
	if err := json.Unmarshal(raw, &p); err != nil {
		return "", 0, ErrTampered
	}
	if m.Now().Unix() > p.X {
		return "", 0, ErrExpired
	}
	return p.U, p.E, nil
}
