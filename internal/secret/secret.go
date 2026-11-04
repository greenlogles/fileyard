// Package secret encrypts the few values that must be stored recoverably.
//
// Almost everything sensitive in FileYard is hashed and never read back:
// passwords with argon2id, session and share and app tokens with SHA-256. A
// TOTP shared secret is the exception — verifying a code requires the original
// bytes, so it cannot be hashed.
//
// Storing it in clear would mean a leaked database dump hands over every user's
// second factor, defeating the point of having one. It is encrypted with
// AES-256-GCM under a key kept in a file beside the data directory.
//
// What this does and does not protect, stated plainly: it defends against a
// database dump alone — a stolen backup, a misconfigured Postgres, an exported
// SQL file. It does not defend against someone who can read the whole data
// directory, because the key lives there too. Splitting them requires an
// external KMS or an operator-supplied passphrase, which is a reasonable future
// option but not something to fake.
package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// KeyFile is the name of the key file inside the data directory.
const KeyFile = "secret.key"

const keyLen = 32 // AES-256

var ErrNoKey = errors.New("encryption key is not available")

type Box struct {
	aead cipher.AEAD
}

// Load reads the key from dataDir, creating one on first run.
//
// The key file is 0600 and the parent directory is left as-is; a homelab admin
// who wants it elsewhere can symlink it or supply FILEYARD_SECRET_KEY.
func Load(dataDir string, envKey string) (*Box, error) {
	var key []byte

	if envKey != "" {
		// An operator-supplied key takes precedence, so the secret can live in
		// a systemd credential or a Docker secret rather than on disk.
		decoded, err := base64.StdEncoding.DecodeString(envKey)
		if err != nil {
			return nil, fmt.Errorf("decode supplied key: %w (expected base64 of %d bytes)", err, keyLen)
		}
		if len(decoded) != keyLen {
			return nil, fmt.Errorf("supplied key is %d bytes, want %d", len(decoded), keyLen)
		}
		key = decoded
	} else {
		path := filepath.Join(dataDir, KeyFile)
		existing, err := os.ReadFile(path)
		switch {
		case err == nil:
			decoded, derr := base64.StdEncoding.DecodeString(string(trimSpace(existing)))
			if derr != nil || len(decoded) != keyLen {
				return nil, fmt.Errorf("%s is corrupt: expected base64 of %d bytes", path, keyLen)
			}
			key = decoded
		case os.IsNotExist(err):
			key = make([]byte, keyLen)
			if _, rerr := rand.Read(key); rerr != nil {
				return nil, fmt.Errorf("generate key: %w", rerr)
			}
			encoded := base64.StdEncoding.EncodeToString(key)
			// O_EXCL so two processes starting together cannot each write a
			// different key and leave one of them unable to decrypt.
			f, werr := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
			if werr != nil {
				return nil, fmt.Errorf("create %s: %w", path, werr)
			}
			if _, werr := f.WriteString(encoded + "\n"); werr != nil {
				f.Close()
				return nil, fmt.Errorf("write %s: %w", path, werr)
			}
			if werr := f.Close(); werr != nil {
				return nil, fmt.Errorf("close %s: %w", path, werr)
			}
		default:
			return nil, fmt.Errorf("read %s: %w", path, err)
		}
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("init cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("init gcm: %w", err)
	}
	return &Box{aead: aead}, nil
}

// Encrypt returns a base64 string carrying nonce and ciphertext.
func (b *Box) Encrypt(plaintext string) (string, error) {
	if b == nil {
		return "", ErrNoKey
	}
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("generate nonce: %w", err)
	}
	// The nonce is prepended rather than stored separately: it is not secret,
	// and keeping it with the ciphertext makes the stored value one opaque
	// string that cannot be mismatched.
	sealed := b.aead.Seal(nonce, nonce, []byte(plaintext), nil)
	return base64.RawStdEncoding.EncodeToString(sealed), nil
}

// Decrypt reverses Encrypt. A tampered value fails rather than returning
// garbage, because GCM authenticates as well as encrypts.
func (b *Box) Decrypt(encoded string) (string, error) {
	if b == nil {
		return "", ErrNoKey
	}
	raw, err := base64.RawStdEncoding.DecodeString(encoded)
	if err != nil {
		return "", fmt.Errorf("decode: %w", err)
	}
	ns := b.aead.NonceSize()
	if len(raw) < ns {
		return "", errors.New("ciphertext is too short")
	}
	plain, err := b.aead.Open(nil, raw[:ns], raw[ns:], nil)
	if err != nil {
		return "", fmt.Errorf("decrypt: %w", err)
	}
	return string(plain), nil
}

func trimSpace(b []byte) []byte {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r' || b[len(b)-1] == ' ') {
		b = b[:len(b)-1]
	}
	return b
}
