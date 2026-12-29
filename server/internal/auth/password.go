package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/argon2"
)

const (
	argonMemory  = 64 * 1024
	argonTime    = 3
	argonThreads = 4
	argonKeyLen  = 32
	argonSaltLen = 16
)

// HashPassword returns a PHC-formatted Argon2id hash.
func HashPassword(password string) (string, error) {
	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	b64 := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, argonMemory, argonTime, argonThreads,
		b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

type phcParams struct {
	memory     uint32
	iterations uint32
	threads    uint8
	salt       []byte
	hash       []byte
}

func parsePHC(encoded string) (phcParams, error) {
	var p phcParams
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return p, errors.New("invalid argon2id hash format")
	}
	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return p, errors.New("unsupported argon2 version")
	}
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &p.memory, &p.iterations, &p.threads); err != nil {
		return p, errors.New("invalid argon2 parameters")
	}
	if p.memory == 0 || p.iterations == 0 || p.threads == 0 || p.memory > 1024*1024 || p.iterations > 100 || p.threads > 64 {
		return p, errors.New("argon2 parameters out of range")
	}
	b64 := base64.RawStdEncoding
	salt, err := b64.DecodeString(parts[4])
	if err != nil {
		return p, errors.New("invalid argon2 salt encoding")
	}
	want, err := b64.DecodeString(parts[5])
	if err != nil {
		return p, errors.New("invalid argon2 hash encoding")
	}
	if len(salt) < 8 {
		return p, errors.New("argon2 salt is too short")
	}
	if len(want) < 16 {
		return p, errors.New("argon2 hash is too short")
	}
	p.salt = salt
	p.hash = want
	return p, nil
}

// ValidatePasswordHash validates that encoded is a usable Argon2id PHC string.
func ValidatePasswordHash(encoded string) error {
	_, err := parsePHC(encoded)
	return err
}

// VerifyPassword checks password against an Argon2id PHC string.
func VerifyPassword(password, encoded string) (bool, error) {
	p, err := parsePHC(encoded)
	if err != nil {
		return false, err
	}
	got := argon2.IDKey([]byte(password), p.salt, p.iterations, p.memory, p.threads, uint32(len(p.hash)))
	return subtle.ConstantTimeCompare(got, p.hash) == 1, nil
}
