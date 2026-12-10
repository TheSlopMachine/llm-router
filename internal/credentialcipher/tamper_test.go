package credentialcipher

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"gorm.io/gorm/schema"
)

func testCipher(t *testing.T, fill byte) *Cipher {
	t.Helper()
	built, err := New(bytes.Repeat([]byte{fill}, KeySize))
	if err != nil {
		t.Fatalf("new cipher: %v", err)
	}
	return built
}

func TestNewRejectsWrongKeyLength(t *testing.T) {
	t.Parallel()
	for _, length := range []int{0, 16, KeySize - 1, KeySize + 1, 64} {
		if _, err := New(make([]byte, length)); !errors.Is(err, ErrInvalidKey) {
			t.Errorf("length %d: want ErrInvalidKey, got %v", length, err)
		}
	}
}

func TestOpenRejectsTamperedAndTruncatedValues(t *testing.T) {
	t.Parallel()
	cipher := testCipher(t, 3)
	sealed, err := cipher.Seal([]byte("payload"))
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(sealed, SealedPrefix))
	if err != nil {
		t.Fatalf("decode sealed value: %v", err)
	}

	flippedBody := bytes.Clone(raw)
	flippedBody[len(flippedBody)-1] ^= 0x01
	flippedNonce := bytes.Clone(raw)
	flippedNonce[0] ^= 0x01

	cases := map[string]string{
		"flipped ciphertext bit": SealedPrefix + base64.StdEncoding.EncodeToString(flippedBody),
		"flipped nonce bit":      SealedPrefix + base64.StdEncoding.EncodeToString(flippedNonce),
		"shorter than the nonce": SealedPrefix + base64.StdEncoding.EncodeToString(raw[:cipher.aead.NonceSize()-1]),
		"nonce only":             SealedPrefix + base64.StdEncoding.EncodeToString(raw[:cipher.aead.NonceSize()]),
		"not base64":             SealedPrefix + "%%%not-base64%%%",
		"empty body":             SealedPrefix,
	}
	for name, value := range cases {
		if plaintext, err := cipher.Open(value); err == nil {
			t.Errorf("%s: opened to %q, want an error", name, plaintext)
		}
	}
	if opened, err := cipher.Open(sealed); err != nil || string(opened) != "payload" {
		t.Fatalf("untouched value must still open: %q %v", opened, err)
	}
}

func TestOpenWithWrongKeyNamesTheCause(t *testing.T) {
	t.Parallel()
	sealed, err := testCipher(t, 1).Seal([]byte("payload"))
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	_, err = testCipher(t, 2).Open(sealed)
	if err == nil || !strings.Contains(err.Error(), "wrong key") {
		t.Fatalf("want an error naming the wrong key, got %v", err)
	}
}

func TestSealOfEmptyPlaintextRoundTrips(t *testing.T) {
	t.Parallel()
	cipher := testCipher(t, 4)
	sealed, err := cipher.Seal(nil)
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	opened, err := cipher.Open(sealed)
	if err != nil || len(opened) != 0 {
		t.Fatalf("open: %q %v", opened, err)
	}
}

func TestDecodeKeyAcceptsPaddedWhitespaceAndRejectsBadInput(t *testing.T) {
	t.Parallel()
	good := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{5}, KeySize))
	if key, err := decodeKey("  " + good + "\n"); err != nil || len(key) != KeySize {
		t.Fatalf("whitespace-wrapped key: len=%d err=%v", len(key), err)
	}
	for _, bad := range []string{"", "###", base64.StdEncoding.EncodeToString(make([]byte, KeySize-1))} {
		if _, err := decodeKey(bad); !errors.Is(err, ErrInvalidKey) {
			t.Errorf("decodeKey(%q): want ErrInvalidKey, got %v", bad, err)
		}
	}
}

func TestInstallConfiguredRequiresPathWithoutKey(t *testing.T) {
	t.Parallel()
	if _, err := InstallConfigured("", "  "); err == nil {
		t.Fatal("no key and no file path must fail")
	}
}

func TestInstallConfiguredRejectsCorruptKeyFile(t *testing.T) {
	path := t.TempDir() + "/credentials.key"
	if err := os.WriteFile(path, []byte("not a key"), 0o600); err != nil {
		t.Fatalf("write key file: %v", err)
	}
	if _, err := InstallConfigured("", path); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("corrupt key file: want ErrInvalidKey, got %v", err)
	}
}

func TestSerializerValueFailsClosedWithoutKey(t *testing.T) {
	previous := installed.Swap(nil)
	t.Cleanup(func() { installed.Store(previous) })

	if _, err := (serializer{}).Value(context.Background(), nil, reflect.Value{}, map[string]any{"api_key": "k"}); !errors.Is(err, ErrKeyMissing) {
		t.Fatalf("Value without key: want ErrKeyMissing, got %v", err)
	}
	if _, err := Current(); !errors.Is(err, ErrKeyMissing) {
		t.Fatalf("Current without key: want ErrKeyMissing, got %v", err)
	}
}

func TestSerializerValueSealsJSON(t *testing.T) {
	previous := installed.Swap(testCipher(t, 6))
	t.Cleanup(func() { installed.Store(previous) })

	value, err := (serializer{}).Value(context.Background(), nil, reflect.Value{}, map[string]any{"api_key": "sk-secret"})
	if err != nil {
		t.Fatalf("value: %v", err)
	}
	text, ok := value.(string)
	if !ok || !strings.HasPrefix(text, SealedPrefix) || strings.Contains(text, "sk-secret") {
		t.Fatalf("stored value must be sealed text, got %#v", value)
	}
	current, err := Current()
	if err != nil {
		t.Fatalf("current: %v", err)
	}
	opened, err := current.Open(text)
	if err != nil || string(opened) != `{"api_key":"sk-secret"}` {
		t.Fatalf("sealed JSON: %q %v", opened, err)
	}
}

func TestSerializerScanRejectsUnsupportedColumnType(t *testing.T) {
	t.Parallel()
	field := &schema.Field{FieldType: reflect.TypeOf(map[string]any{})}
	err := (serializer{}).Scan(context.Background(), field, reflect.Value{}, 42)
	if err == nil || !strings.Contains(err.Error(), "unsupported column type") {
		t.Fatalf("want unsupported column type error, got %v", err)
	}
}
