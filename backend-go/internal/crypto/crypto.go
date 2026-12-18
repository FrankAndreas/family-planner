// Package crypto encrypts the stored calendar credentials (secret iCal addresses, iCloud app passwords) at rest with
// AES-256-GCM, as app/crypto.py does, so a token either one made opens in the other.
//
// The key is 32 random bytes, base64, in the file ENC_KEY_FILE (a Docker secret, /run/secrets/enc_key). It is read on
// every call, so tests can change it; it is never logged. A token is "v1:" + base64(12-byte nonce, ciphertext, 16-byte
// tag), with no associated data.
package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/frankandreas/family-planner/backend-go/internal/config"
	"github.com/frankandreas/family-planner/backend-go/internal/pytext"
)

const (
	prefix     = "v1:"
	nonceBytes = 12
	tagBytes   = 16
)

var (
	// ErrKeyMissing: no usable key; the backend refuses to start without one.
	ErrKeyMissing = errors.New("no usable encryption key")
	// ErrCannotDecrypt: a stored credential doesn't open with this key (another key, or damaged).
	ErrCannotDecrypt = errors.New("cannot decrypt")
)

// problem is an error that is one of the sentinels and says more in its own words.
type problem struct {
	kind error
	text string
}

func (p *problem) Error() string        { return p.text }
func (p *problem) Is(target error) bool { return target == p.kind }

// KeyFile is where the key is: ENC_KEY_FILE, or the Docker secret.
func KeyFile() string { return config.Env("ENC_KEY_FILE", "/run/secrets/enc_key") }

// LoadKey reads the key. The errors are ErrKeyMissing, with the text that says how to make one.
func LoadKey() ([]byte, error) {
	path := KeyFile()
	hint := fmt.Sprintf("Make one with: head -c 32 /dev/urandom | base64 > %s (see README_DOCKER.md)", path)
	fail := func(format string, args ...any) ([]byte, error) {
		return nil, &problem{ErrKeyMissing, fmt.Sprintf(format, args...) + " " + hint}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return fail("No encryption key at %s.", path)
	}
	text := pytext.Strip(string(raw))
	// Python's b64decode(validate=True) takes only the alphabet, with its padding; Go's decoder skips line breaks
	key, err := base64.StdEncoding.DecodeString(text)
	if err != nil || strings.ContainsAny(text, "\r\n") {
		return fail("The encryption key at %s isn't base64.", path)
	}
	if len(key) != 32 {
		return fail("The encryption key at %s must be 32 bytes, not %d.", path, len(key))
	}
	return key, nil
}

func aead() (cipher.AEAD, error) {
	key, err := LoadKey()
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// Encrypt seals plain with a fresh nonce.
func Encrypt(plain string) (string, error) {
	gcm, err := aead()
	if err != nil {
		return "", err
	}
	nonce := make([]byte, nonceBytes)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return prefix + base64.StdEncoding.EncodeToString(gcm.Seal(nonce, nonce, []byte(plain), nil)), nil
}

// Decrypt opens a token. A token that doesn't open is ErrCannotDecrypt; a missing key is ErrKeyMissing.
func Decrypt(token string) (string, error) {
	rest, ok := strings.CutPrefix(token, prefix)
	if !ok {
		return "", &problem{ErrCannotDecrypt, "unknown format"}
	}
	gcm, err := aead()
	if err != nil {
		return "", err
	}
	cannot := &problem{ErrCannotDecrypt, "doesn't open with this key"}
	raw, err := base64.StdEncoding.DecodeString(rest)
	// Not a nonce and a tag: gcm.Open would panic on a short nonce
	if err != nil || strings.ContainsAny(rest, "\r\n") || len(raw) < nonceBytes+tagBytes {
		return "", cannot
	}
	plain, err := gcm.Open(nil, raw[:nonceBytes], raw[nonceBytes:], nil)
	if err != nil || !utf8.Valid(plain) {
		return "", cannot
	}
	return string(plain), nil
}
