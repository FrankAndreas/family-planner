package crypto_test

import (
	"bufio"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/frankandreas/family-planner/backend-go/internal/crypto"
)

const url = "https://calendar.google.com/calendar/ical/x/private-abc/basic.ics"

// newKey writes a random key to a file of its own and points ENC_KEY_FILE at it.
func newKey(t *testing.T) string {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "enc_key")
	if err := os.WriteFile(path, []byte(base64.StdEncoding.EncodeToString(key)), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ENC_KEY_FILE", path)
	return path
}

func TestRoundTrip(t *testing.T) {
	newKey(t)
	token, err := crypto.Encrypt(url)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(token, "v1:") || strings.Contains(token, "private-abc") {
		t.Errorf("token = %q", token)
	}
	plain, err := crypto.Decrypt(token)
	if err != nil || plain != url {
		t.Errorf("Decrypt = %q, %v", plain, err)
	}
}

func TestTwoEncryptionsDiffer(t *testing.T) {
	newKey(t)
	a, _ := crypto.Encrypt("a")
	b, _ := crypto.Encrypt("a")
	if a == b {
		t.Error("two encryptions of the same text are equal")
	}
}

func TestWrongKeyFails(t *testing.T) {
	newKey(t)
	token, _ := crypto.Encrypt("a")
	newKey(t)
	if _, err := crypto.Decrypt(token); !errors.Is(err, crypto.ErrCannotDecrypt) {
		t.Errorf("err = %v, want ErrCannotDecrypt", err)
	}
}

func TestGarbageTokenFails(t *testing.T) {
	newKey(t)
	for _, token := range []string{"v1:bm9wZQ==", "v1:", "v1:!!!", "plain text", "", "v2:bm9wZQ=="} {
		if _, err := crypto.Decrypt(token); !errors.Is(err, crypto.ErrCannotDecrypt) {
			t.Errorf("Decrypt(%q) = %v, want ErrCannotDecrypt", token, err)
		}
	}
}

func TestMissingOrShortKey(t *testing.T) {
	for name, content := range map[string]*string{
		"none":      nil,
		"empty":     ptr(""),
		"too short": ptr("dG9vIHNob3J0"),
		"not b64":   ptr("not base64 at all!"),
		"newline":   ptr(strings.Repeat("A", 20) + "\n" + strings.Repeat("A", 24)),
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "enc_key")
			if content != nil {
				if err := os.WriteFile(path, []byte(*content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("ENC_KEY_FILE", path)
			_, err := crypto.LoadKey()
			if !errors.Is(err, crypto.ErrKeyMissing) {
				t.Fatalf("err = %v, want ErrKeyMissing", err)
			}
			// The hint names the file and says how to make one
			if !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "head -c 32 /dev/urandom | base64 > "+path) {
				t.Errorf("message = %q", err)
			}
		})
	}
}

func ptr(s string) *string { return &s }

func TestTheMessagesSayWhatIsWrong(t *testing.T) {
	path := filepath.Join(t.TempDir(), "enc_key")
	t.Setenv("ENC_KEY_FILE", path)
	_, err := crypto.LoadKey()
	if want := "No encryption key at " + path + ". Make one with:"; err == nil || !strings.HasPrefix(err.Error(), want) {
		t.Errorf("missing: %v", err)
	}
	os.WriteFile(path, []byte("not base64 at all!"), 0o600)
	_, err = crypto.LoadKey()
	if want := "The encryption key at " + path + " isn't base64. Make one with:"; err == nil || !strings.HasPrefix(err.Error(), want) {
		t.Errorf("not base64: %v", err)
	}
	os.WriteFile(path, []byte("dG9vIHNob3J0"), 0o600)
	_, err = crypto.LoadKey()
	if want := "The encryption key at " + path + " must be 32 bytes, not 9. Make one with:"; err == nil || !strings.HasPrefix(err.Error(), want) {
		t.Errorf("short: %v", err)
	}
}

func TestKeyFileWithTrailingNewline(t *testing.T) {
	path := newKey(t)
	text, _ := os.ReadFile(path)
	os.WriteFile(path, append(text, '\n'), 0o600)
	key, err := crypto.LoadKey()
	if err != nil || len(key) != 32 {
		t.Errorf("LoadKey = %d bytes, %v", len(key), err)
	}
}

func TestDefaultKeyFile(t *testing.T) {
	t.Setenv("ENC_KEY_FILE", "")
	_, err := crypto.LoadKey()
	if err == nil || !strings.Contains(err.Error(), "/run/secrets/enc_key") {
		t.Errorf("err = %v", err)
	}
}

// fixture is a line of a .jsonl file in testdata
type fixture struct {
	Token string `json:"token"`
	Plain string `json:"plain"`
}

func lines(t *testing.T, name string) []fixture {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []fixture
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		var entry fixture
		if err := json.Unmarshal(scanner.Bytes(), &entry); err != nil {
			t.Fatal(err)
		}
		out = append(out, entry)
	}
	return out
}

// Tokens made by Python's crypto.encrypt (testdata/python-tokens.py, run once in Docker) with an invented key
func TestDecryptOpensPythonTokens(t *testing.T) {
	t.Setenv("ENC_KEY_FILE", filepath.Join("testdata", "enc_key"))
	tokens := lines(t, "python-tokens.jsonl")
	if len(tokens) != 3 {
		t.Fatalf("%d tokens in the fixture, want 3", len(tokens))
	}
	for _, entry := range tokens {
		got, err := crypto.Decrypt(entry.Token)
		if err != nil || got != entry.Plain {
			t.Errorf("Decrypt(%.12s…) = %q, %v; want %q", entry.Token, got, err, entry.Plain)
		}
	}
}

// go-tokens.jsonl holds tokens Go made with the same key; Python opened them (testdata/python-tokens.py) and wrote what
// it read to go-tokens-opened.txt, one JSON string per line. A token Go makes now has the same make-up.
func TestPythonOpensGoTokens(t *testing.T) {
	t.Setenv("ENC_KEY_FILE", filepath.Join("testdata", "enc_key"))
	made := lines(t, "go-tokens.jsonl")
	opened, err := os.ReadFile(filepath.Join("testdata", "go-tokens-opened.txt"))
	if err != nil {
		t.Fatal(err)
	}
	read := strings.Split(strings.TrimSuffix(string(opened), "\n"), "\n")
	if len(made) != 3 || len(read) != len(made) {
		t.Fatalf("%d Go tokens, %d opened by Python, want 3 each", len(made), len(read))
	}
	for i, entry := range made {
		var plain string
		if err := json.Unmarshal([]byte(read[i]), &plain); err != nil || plain != entry.Plain {
			t.Errorf("Python read %q from token %d, want %q (%v)", plain, i, entry.Plain, err)
		}
		// Still the tokens of the code as it is
		if got, err := crypto.Decrypt(entry.Token); err != nil || got != entry.Plain {
			t.Errorf("Decrypt(Go token %d) = %q, %v", i, got, err)
		}
		fresh, err := crypto.Encrypt(entry.Plain)
		if err != nil {
			t.Fatal(err)
		}
		if shape(t, fresh) != shape(t, entry.Token) {
			t.Errorf("token %d: a new one is %s, the one Python opened %s", i, shape(t, fresh), shape(t, entry.Token))
		}
	}
}

// shape is the prefix and the size of what the base64 holds: 12 bytes of nonce, the text, 16 bytes of tag.
func shape(t *testing.T, token string) string {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(token, "v1:"))
	if err != nil || !strings.HasPrefix(token, "v1:") {
		t.Fatalf("token %q: %v", token, err)
	}
	return fmt.Sprintf("v1:%d bytes", len(raw))
}

// WRITE_GO_TOKENS=1 makes testdata/go-tokens.jsonl again (once; then run testdata/python-tokens.py in Docker)
func TestWriteGoTokens(t *testing.T) {
	if os.Getenv("WRITE_GO_TOKENS") == "" {
		t.Skip("only to make the fixture")
	}
	t.Setenv("ENC_KEY_FILE", filepath.Join("testdata", "enc_key"))
	var out strings.Builder
	for _, entry := range lines(t, "python-tokens.jsonl") {
		token, err := crypto.Encrypt(entry.Plain)
		if err != nil {
			t.Fatal(err)
		}
		line, _ := json.Marshal(fixture{token, entry.Plain})
		out.Write(line)
		out.WriteString("\n")
	}
	if err := os.WriteFile(filepath.Join("testdata", "go-tokens.jsonl"), []byte(out.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}
