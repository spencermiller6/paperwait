// Package inbox is how email sources work: each has its own address, which
// the user subscribes to newsletters and alerts with, or forwards mail to.
// Whatever arrives at an address becomes stories in its source.
package inbox

import (
	"crypto/rand"
	"encoding/base32"
	"errors"
	"strings"

	"myfeed/internal/store"
)

// tokenBytes is the randomness in an address: 80 bits, which no one will
// guess, as anyone who knows an address can put stories in its source.
const tokenBytes = 10

// NewURL makes a new email source's URL: a mailto: URL for a random address
// at domain, the domain myfeed receives mail for.
func NewURL(domain string) (string, error) {
	if domain == "" {
		return "", errors.New("myfeed isn't set up to receive email")
	}
	b := make([]byte, tokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	token := strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b))
	return store.EmailScheme + token + "@" + strings.ToLower(domain), nil
}

// Address is the email address of a source's URL.
func Address(url string) string {
	return strings.TrimPrefix(url, store.EmailScheme)
}
