// Admin login: one admin account, a signed session cookie, and a limit on password guesses.
//
// There is no user database. The password hash and a session secret come from the environment
// (see auth_bcrypt.go). After a correct login the server hands out a token the browser sends back as a
// cookie. The token is signed with the secret, so every server replica can check it without sharing any
// state, and nobody can forge or extend one without the secret. The price of that: a token can't be
// revoked before it expires, short of changing the secret.
//
// This file uses only the standard library, so it can be tested without Gin or bcrypt.
package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	adminUsername = "admin"
	adminCookie   = "pc_admin"
	sessionTTL    = 4 * time.Hour

	maxLoginFailures = 5           // failed logins allowed per client address...
	loginFailWindow  = time.Minute // ...within this window
	minSecretLen     = 32
)

var (
	ErrBadCredentials  = errors.New("invalid username or password")
	ErrTooManyAttempts = errors.New("too many failed logins, try again in a minute")
)

type Auth struct {
	secret  []byte
	check   func(username, password string) bool
	limiter *loginLimiter
	now     func() time.Time // replaced in tests
}

// NewAuth returns an Auth that accepts whatever check accepts. The secret signs session tokens and must
// be the same on every replica.
func NewAuth(secret string, check func(username, password string) bool) (*Auth, error) {
	if len(secret) < minSecretLen {
		return nil, fmt.Errorf("SESSION_SECRET must be at least %d characters (try: openssl rand -hex 32)", minSecretLen)
	}
	a := &Auth{secret: []byte(secret), check: check, now: time.Now}
	a.limiter = newLoginLimiter(func() time.Time { return a.now() })
	return a, nil
}

// Login checks the credentials and returns a session token. clientKey identifies the caller (its IP
// address) for the guess limit; failures are counted per key, and a success clears them.
func (a *Auth) Login(username, password, clientKey string) (string, error) {
	if a.limiter.blocked(clientKey) {
		return "", ErrTooManyAttempts
	}
	if !a.check(username, password) {
		a.limiter.fail(clientKey)
		return "", ErrBadCredentials
	}
	a.limiter.reset(clientKey)
	return a.sign(adminUsername, a.now().Add(sessionTTL)), nil
}

// Verify reports whether token is a valid, unexpired admin session.
func (a *Auth) Verify(token string) bool {
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return false
	}
	got, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || !hmac.Equal(got, a.mac(parts[0])) { // constant-time comparison
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return false
	}
	var p struct {
		User string `json:"u"`
		Exp  int64  `json:"exp"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return false
	}
	return p.User == adminUsername && a.now().Unix() < p.Exp
}

func (a *Auth) sign(user string, exp time.Time) string {
	raw, _ := json.Marshal(struct {
		User string `json:"u"`
		Exp  int64  `json:"exp"`
	}{user, exp.Unix()})
	payload := base64.RawURLEncoding.EncodeToString(raw)
	return payload + "." + base64.RawURLEncoding.EncodeToString(a.mac(payload))
}

func (a *Auth) mac(payload string) []byte {
	h := hmac.New(sha256.New, a.secret)
	h.Write([]byte(payload))
	return h.Sum(nil)
}

// loginLimiter counts recent failed logins per client. It lives in memory, so each server replica keeps
// its own counts: with N replicas behind the load balancer an attacker gets up to N times the limit.
type loginLimiter struct {
	mu    sync.Mutex
	fails map[string][]time.Time
	now   func() time.Time
}

func newLoginLimiter(now func() time.Time) *loginLimiter {
	return &loginLimiter{fails: map[string][]time.Time{}, now: now}
}

// recent drops failures older than the window and returns what's left. Callers hold the lock.
func (l *loginLimiter) recent(key string) []time.Time {
	cutoff := l.now().Add(-loginFailWindow)
	kept := l.fails[key][:0]
	for _, t := range l.fails[key] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) == 0 {
		delete(l.fails, key)
		return nil
	}
	l.fails[key] = kept
	return kept
}

func (l *loginLimiter) blocked(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.recent(key)) >= maxLoginFailures
}

func (l *loginLimiter) fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.fails) > 1000 { // keep memory bounded when many different clients fail once
		for k := range l.fails {
			l.recent(k)
		}
	}
	l.fails[key] = append(l.recent(key), l.now())
}

func (l *loginLimiter) reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.fails, key)
}
