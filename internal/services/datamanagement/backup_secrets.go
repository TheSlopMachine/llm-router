package datamanagement

import (
	"crypto/rand"
	"encoding/json"
	"fmt"

	stdErrors "errors"

	"golang.org/x/crypto/argon2"

	"github.com/TheSlopMachine/llm-router/internal/credentialcipher"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
)

// secretsCheckValue is the known value sealed into the manifest check.
const secretsCheckValue = backupFormat

// Argon2id parameters of new password backups. Imports read them from the
// manifest, so they can change without breaking older files.
const (
	keyDerivationAlgorithm = "argon2id"
	keyDerivationTime      = 3
	keyDerivationMemoryKiB = 64 * 1024
	keyDerivationThreads   = 4
	keyDerivationSaltBytes = 16
	// maxKeyDerivationMemoryKiB caps what an imported manifest may ask for.
	maxKeyDerivationMemoryKiB = 256 * 1024
	maxKeyDerivationTime      = 10
	maxKeyDerivationThreads   = 16
)

// secretCodec writes and reads the secrets of one backup. A nil cipher
// writes them as plain JSON.
type secretCodec struct {
	cipher *credentialcipher.Cipher
}

// seal encodes a secret for data.json.
func (codec secretCodec) seal(value any) (SecretValue, error) {
	plaintext, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode secret: %w", err)
	}
	if codec.cipher == nil {
		return plaintext, nil
	}
	sealed, err := codec.cipher.Seal(plaintext)
	if err != nil {
		return nil, err
	}
	return json.Marshal(sealed)
}

// open decodes a secret of data.json into target.
func (codec secretCodec) open(value SecretValue, target any) error {
	if len(value) == 0 {
		return fmt.Errorf("%w: a secret is missing", ErrBackupInvalid)
	}
	plaintext := []byte(value)
	if codec.cipher != nil {
		var sealed string
		if err := json.Unmarshal(value, &sealed); err != nil {
			return fmt.Errorf("%w: a secret is not encrypted", ErrBackupInvalid)
		}
		opened, err := codec.cipher.Open(sealed)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrBackupInvalid, err)
		}
		plaintext = opened
	}
	if err := json.Unmarshal(plaintext, target); err != nil {
		return fmt.Errorf("%w: decode secret: %v", ErrBackupInvalid, err)
	}
	return nil
}

// newExportSecrets builds the codec and the manifest part of a new backup.
func newExportSecrets(mode SecretsMode, password string) (secretCodec, SecretsManifest, error) {
	manifest := SecretsManifest{Mode: mode}
	var codec secretCodec
	switch mode {
	case SecretsNone, SecretsPlain:
		return codec, manifest, nil
	case SecretsRouterKey:
		current, err := credentialcipher.Current()
		if err != nil {
			return codec, manifest, err
		}
		codec.cipher = current
	case SecretsPassword:
		if password == "" {
			return codec, manifest, fmt.Errorf("a password is required to encrypt with a password: %w", apierrors.ErrInvalidInput)
		}
		salt := make([]byte, keyDerivationSaltBytes)
		if _, err := rand.Read(salt); err != nil {
			return codec, manifest, fmt.Errorf("generate salt: %w", err)
		}
		manifest.KeyDerivation = &KeyDerivation{
			Algorithm: keyDerivationAlgorithm,
			Salt:      salt,
			Time:      keyDerivationTime,
			MemoryKiB: keyDerivationMemoryKiB,
			Threads:   keyDerivationThreads,
		}
		derived, err := passwordCipher(password, manifest.KeyDerivation)
		if err != nil {
			return codec, manifest, err
		}
		codec.cipher = derived
	default:
		return codec, manifest, fmt.Errorf("unknown secrets mode %q: %w", mode, apierrors.ErrInvalidInput)
	}
	check, err := codec.seal(secretsCheckValue)
	if err != nil {
		return codec, manifest, err
	}
	manifest.Check = check
	return codec, manifest, nil
}

// importSecrets builds the codec of a backup being read and proves the key
// with the manifest check.
func importSecrets(manifest SecretsManifest, password string) (secretCodec, error) {
	var codec secretCodec
	wrongKey := ErrBackupKeyMismatch
	switch manifest.Mode {
	case SecretsNone, SecretsPlain:
		return codec, nil
	case SecretsRouterKey:
		current, err := credentialcipher.Current()
		if err != nil {
			return codec, err
		}
		codec.cipher = current
	case SecretsPassword:
		if password == "" {
			return codec, ErrBackupPasswordRequired
		}
		derived, err := passwordCipher(password, manifest.KeyDerivation)
		if err != nil {
			return codec, err
		}
		codec.cipher = derived
		wrongKey = ErrBackupPasswordWrong
	default:
		return codec, fmt.Errorf("%w: unknown secrets mode %q", ErrBackupInvalid, manifest.Mode)
	}
	var check string
	if err := codec.open(manifest.Check, &check); err != nil || check != secretsCheckValue {
		return codec, wrongKey
	}
	return codec, nil
}

// passwordCipher derives the AES key of a password backup.
func passwordCipher(password string, derivation *KeyDerivation) (*credentialcipher.Cipher, error) {
	if derivation == nil || derivation.Algorithm != keyDerivationAlgorithm || len(derivation.Salt) == 0 ||
		derivation.Time == 0 || derivation.Time > maxKeyDerivationTime ||
		derivation.MemoryKiB == 0 || derivation.MemoryKiB > maxKeyDerivationMemoryKiB ||
		derivation.Threads == 0 || derivation.Threads > maxKeyDerivationThreads {
		return nil, fmt.Errorf("%w: unsupported key derivation", ErrBackupInvalid)
	}
	key := argon2.IDKey([]byte(password), derivation.Salt, derivation.Time, derivation.MemoryKiB, derivation.Threads, credentialcipher.KeySize)
	derived, err := credentialcipher.New(key)
	if err != nil {
		return nil, stdErrors.Join(ErrBackupInvalid, err)
	}
	return derived, nil
}
