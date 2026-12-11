// hashpw makes the two secrets the admin login needs, ready to paste into .env:
//
//	go run ./cmd/hashpw
//
// It reads the password from stdin (the text you type is visible; to hide it run
// `stty -echo; go run ./cmd/hashpw; stty echo`) and prints ADMIN_PASSWORD_HASH and a random SESSION_SECRET.
package main

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"strings"

	"golang.org/x/crypto/bcrypt"
)

func main() {
	fmt.Fprint(os.Stderr, "Admin password: ")
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		fmt.Fprintln(os.Stderr, "\nno password read")
		os.Exit(1)
	}
	password := strings.TrimRight(line, "\r\n")
	if len(password) < 12 {
		fmt.Fprintln(os.Stderr, "\nuse at least 12 characters")
		os.Exit(1)
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil { // bcrypt only uses the first 72 bytes and refuses longer passwords
		fmt.Fprintln(os.Stderr, "\n"+err.Error())
		os.Exit(1)
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		fmt.Fprintln(os.Stderr, "\n"+err.Error())
		os.Exit(1)
	}

	fmt.Fprintln(os.Stderr, "\nPaste these two lines into .env (keep the single quotes; the hash contains $):")
	fmt.Printf("ADMIN_PASSWORD_HASH='%s'\n", hash)
	fmt.Printf("SESSION_SECRET=%s\n", hex.EncodeToString(secret))
}
