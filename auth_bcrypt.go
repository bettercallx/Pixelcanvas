// Wires the admin login to the environment: ADMIN_PASSWORD_HASH (a bcrypt hash) and SESSION_SECRET.
// Make both with: go run ./cmd/hashpw
package main

import (
	"crypto/subtle"
	"fmt"

	"golang.org/x/crypto/bcrypt"
)

// NewAuthFromEnv returns nil, nil when no hash is set: admin features are then switched off.
// A hash that isn't valid bcrypt, or a missing/short secret, is an error so a bad setup stops the server
// at startup instead of quietly leaving admin broken.
func NewAuthFromEnv(hash, secret string) (*Auth, error) {
	if hash == "" {
		return nil, nil
	}
	if _, err := bcrypt.Cost([]byte(hash)); err != nil {
		return nil, fmt.Errorf("ADMIN_PASSWORD_HASH is not a valid bcrypt hash (%w); in .env wrap it in single quotes, because it contains $ characters", err)
	}
	hashed := []byte(hash)
	check := func(username, password string) bool {
		userOK := subtle.ConstantTimeCompare([]byte(username), []byte(adminUsername)) == 1
		// always run the (slow) comparison, so response time doesn't reveal whether the username was right
		passOK := bcrypt.CompareHashAndPassword(hashed, []byte(password)) == nil
		return userOK && passOK
	}
	return NewAuth(secret, check)
}
