package main

import (
	"strings"
	"testing"
	"time"
)

const testSecret = "0123456789abcdef0123456789abcdef" // 32 chars

func newTestAuth(t *testing.T) (*Auth, *time.Time) {
	t.Helper()
	a, err := NewAuth(testSecret, func(u, p string) bool { return u == "admin" && p == "correct horse" })
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	a.now = func() time.Time { return clock }
	return a, &clock
}

func TestNewAuthRejectsShortSecret(t *testing.T) {
	if _, err := NewAuth("short", func(string, string) bool { return true }); err == nil {
		t.Fatal("a short secret must be refused")
	}
}

func TestLoginAndVerify(t *testing.T) {
	a, _ := newTestAuth(t)
	tok, err := a.Login("admin", "correct horse", "1.2.3.4")
	if err != nil || !a.Verify(tok) {
		t.Fatalf("login failed: token=%q err=%v", tok, err)
	}
	if _, err := a.Login("admin", "wrong", "1.2.3.4"); err != ErrBadCredentials {
		t.Errorf("wrong password: err = %v, want ErrBadCredentials", err)
	}
	if _, err := a.Login("root", "correct horse", "1.2.3.4"); err != ErrBadCredentials {
		t.Errorf("wrong username: err = %v, want ErrBadCredentials", err)
	}
}

func TestVerifyRejectsBadTokens(t *testing.T) {
	a, clock := newTestAuth(t)
	tok, _ := a.Login("admin", "correct horse", "k")
	payload, sig, _ := strings.Cut(tok, ".")

	other, _ := NewAuth("ffffffffffffffffffffffffffffffff", func(string, string) bool { return true })
	other.now = a.now
	foreign, _ := other.Login("admin", "x", "k")

	forged := a.sign("admin", clock.Add(24*365*time.Hour)) // validly built, but then we tamper with it
	fp, fs, _ := strings.Cut(forged, ".")
	_ = fs

	bad := map[string]string{
		"empty":               "",
		"no dot":              "abc",
		"three parts":         tok + ".x",
		"not base64":          "!!!." + sig,
		"payload swapped":     fp + "." + sig, // signature of another payload
		"truncated signature": payload + "." + sig[:len(sig)-2],
		"signed by other key": foreign,
		"tampered payload":    payload + "A." + sig,
		"empty signature":     payload + ".",
		"just the signature":  "." + sig,
	}
	for name, token := range bad {
		if a.Verify(token) {
			t.Errorf("%s: token accepted", name)
		}
	}
}

func TestSessionExpires(t *testing.T) {
	a, clock := newTestAuth(t)
	tok, _ := a.Login("admin", "correct horse", "k")
	*clock = clock.Add(sessionTTL - time.Minute)
	if !a.Verify(tok) {
		t.Fatal("token should still be valid just before expiry")
	}
	*clock = clock.Add(2 * time.Minute)
	if a.Verify(tok) {
		t.Fatal("token must expire after sessionTTL")
	}
}

func TestLoginRateLimit(t *testing.T) {
	a, clock := newTestAuth(t)
	for i := 0; i < maxLoginFailures; i++ {
		if _, err := a.Login("admin", "nope", "9.9.9.9"); err != ErrBadCredentials {
			t.Fatalf("attempt %d: err = %v", i+1, err)
		}
	}
	// blocked now, even with the right password
	if _, err := a.Login("admin", "correct horse", "9.9.9.9"); err != ErrTooManyAttempts {
		t.Fatalf("after %d failures: err = %v, want ErrTooManyAttempts", maxLoginFailures, err)
	}
	// someone else is unaffected
	if _, err := a.Login("admin", "correct horse", "8.8.8.8"); err != nil {
		t.Errorf("other client blocked: %v", err)
	}
	// after the window the first client may try again, and success clears the count
	*clock = clock.Add(loginFailWindow + time.Second)
	if _, err := a.Login("admin", "correct horse", "9.9.9.9"); err != nil {
		t.Fatalf("after the window: %v", err)
	}
	for i := 0; i < maxLoginFailures-1; i++ {
		a.Login("admin", "nope", "9.9.9.9")
	}
	if _, err := a.Login("admin", "correct horse", "9.9.9.9"); err != nil {
		t.Errorf("4 failures then success must work: %v", err)
	}
}

func TestLimiterForgetsOldClients(t *testing.T) {
	a, clock := newTestAuth(t)
	for i := 0; i < 1500; i++ {
		a.limiter.fail(string(rune('a'+i%26)) + strings.Repeat("x", i)) // 1500 different clients
	}
	*clock = clock.Add(2 * loginFailWindow)
	a.limiter.fail("trigger sweep")
	if n := len(a.limiter.fails); n > 2 {
		t.Errorf("limiter kept %d stale clients, want the old ones swept", n)
	}
}
