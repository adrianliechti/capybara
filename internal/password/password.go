// Package password has the password of the machine: what the disk keeps of it,
// and the conversation on the console that sets it.
package password

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	// File is where the record of the password is.
	File = "etc/password"

	shortest = 8   // characters
	longest  = 128 // bytes

	// Whoever gets the record has to do this much for every guess.
	kind   = "pbkdf2-sha256"
	rounds = 600_000
	size   = 32
)

// Valid says why a password cannot be one.
func Valid(text string) error {
	switch {
	case !utf8.ValidString(text):
		return errors.New("it has characters that Capybara does not know")
	case utf8.RuneCountInString(text) < shortest:
		return fmt.Errorf("it needs %d characters or more", shortest)
	case len(text) > longest:
		return errors.New("it is too long")
	}
	return nil
}

// Record returns what to keep of a password: one line of printable ASCII, from
// which nobody can tell the password.
func Record(text string) (string, error) {
	if err := Valid(text); err != nil {
		return "", err
	}
	salt := make([]byte, 16)
	rand.Read(salt)
	key, err := pbkdf2.Key(sha256.New, text, salt, rounds, size)
	if err != nil {
		return "", err
	}
	code := base64.RawStdEncoding
	return fmt.Sprintf("%s %d %s %s", kind, rounds, code.EncodeToString(salt), code.EncodeToString(key)), nil
}

// Check tells whether a record is that of a password.
func Check(record, text string) bool {
	words := strings.Fields(record)
	if len(words) != 4 || words[0] != kind || len(text) > longest {
		return false
	}
	n, err := strconv.Atoi(words[1])
	if err != nil || n < 1 || n > 100*rounds {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(words[2])
	if err != nil {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(words[3])
	if err != nil || len(want) != size {
		return false
	}
	key, err := pbkdf2.Key(sha256.New, text, salt, n, size)
	return err == nil && subtle.ConstantTimeCompare(key, want) == 1
}
