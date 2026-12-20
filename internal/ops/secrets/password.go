// Package secrets provides credential helpers for maintainer ops.
package secrets

import (
	"crypto/rand"
	"fmt"
	"io"
	"strings"
)

const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789._~-"

// GeneratePassword returns a URL-safe password of the requested length.
// Characters are limited to letters, digits, '.', '_', '~', and '-' so values
// are safe to embed in DATABASE_URL without encoding.
func GeneratePassword(length int) (string, error) {
	return GeneratePasswordFrom(rand.Reader, length)
}

// GeneratePasswordFrom is the testable form of GeneratePassword.
func GeneratePasswordFrom(r io.Reader, length int) (string, error) {
	if length < 1 {
		return "", fmt.Errorf("password length must be at least 1")
	}
	buf := make([]byte, length)
	limit := bigMod(len(alphabet))
	for i := 0; i < length; {
		var b [1]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return "", fmt.Errorf("read random: %w", err)
		}
		if int(b[0]) >= limit {
			continue
		}
		buf[i] = alphabet[int(b[0])%len(alphabet)]
		i++
	}
	return string(buf), nil
}

func bigMod(n int) int {
	return 256 - (256 % n)
}

// PasswordOK reports whether a password matches the bootstrap Secret contract.
func PasswordOK(password string, minLen int) bool {
	if len(password) < minLen {
		return false
	}
	for _, r := range password {
		if !strings.ContainsRune(alphabet, r) {
			return false
		}
	}
	return true
}
