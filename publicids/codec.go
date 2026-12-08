// Package publicids maps import and projection identifiers to an opaque HTTP
// representation while keeping existing Catalog and cross-module references.
package publicids

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

const (
	publicPrefix = "cat-v1:"
	cursorPrefix = "cat-page-v1."
)

var errPublicReference = errors.New("invalid public catalog reference")

// Codec keeps the durable import IDs inside the application. Tokens are stable
// for the life of the deployment's purpose-specific key.
type Codec struct {
	identityKey    []byte
	cursorNonceKey []byte
	etagKey        []byte
	cursor         cipher.AEAD
	issued         IssuedReferences
}

func New(key []byte) (*Codec, error) {
	if len(key) != 32 {
		return nil, errors.New("catalog public identifier key must contain exactly 32 bytes")
	}
	block, err := aes.NewCipher(deriveKey(key, "catalog public cursor v1"))
	if err != nil {
		return nil, err
	}
	cursor, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Codec{
		identityKey:    deriveKey(key, "catalog public identifier v1"),
		cursorNonceKey: deriveKey(key, "catalog public cursor nonce v1"),
		etagKey:        deriveKey(key, "catalog public etag v1"),
		cursor:         cursor,
	}, nil
}

func (c *Codec) etagRevision(scope, upstreamETag string) string {
	mac := hmac.New(sha256.New, c.etagKey)
	_, _ = mac.Write([]byte(scope))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(upstreamETag))
	return hex.EncodeToString(mac.Sum(nil)[:16])
}

func deriveKey(key []byte, label string) []byte {
	digest := hmac.New(sha256.New, key)
	digest.Write([]byte(label))
	return digest.Sum(nil)
}

// sourceIdentifier recognizes the Catalog namespaces that contain internal
// 128-bit source digests. Ordinary identifiers and public course codes remain
// valid without translation. The namespace is associated with the cipher key.
func sourceIdentifier(value string) (string, []byte, bool) {
	namespace, suffix, ok := strings.Cut(value, ":")
	if !ok || (namespace != "buaa" && namespace != "sports" && namespace != "display") {
		return "", nil, false
	}
	kind, digest, ok := strings.Cut(suffix, ":")
	if !ok || len(kind) > 32 || !validKind(kind) || len(digest) != hex.EncodedLen(aes.BlockSize) || strings.ToLower(digest) != digest {
		return "", nil, false
	}
	decoded, err := hex.DecodeString(digest)
	return namespace + ":" + kind + ":", decoded, err == nil
}

func validKind(kind string) bool {
	if kind == "" {
		return false
	}
	for _, char := range kind {
		if (char < 'a' || char > 'z') && char != '_' {
			return false
		}
	}
	return true
}

func (c *Codec) externalID(value string) string {
	if raw, ok := strings.CutPrefix(value, "catalog:"); ok {
		return "catalog:" + c.externalSourceID(raw)
	}
	if activity, ok := activityIdentifier(value); ok {
		return activity.wrap(c.externalSourceID(activity.target))
	}
	return c.externalSourceID(value)
}

func (c *Codec) externalSourceID(value string) string {
	kind, digest, ok := sourceIdentifier(value)
	if !ok {
		return value
	}
	// Each identifier uses exactly one AES block and a namespace-specific
	// key, making the mapping a permutation with no collisions or stored map.
	block, _ := aes.NewCipher(deriveKey(c.identityKey, kind))
	block.Encrypt(digest, digest)
	return publicPrefix + kind + hex.EncodeToString(digest)
}

func (c *Codec) internalID(value string) (string, error) {
	if raw, ok := strings.CutPrefix(value, "catalog:"); ok {
		id, err := c.internalSourceID(raw)
		return "catalog:" + id, err
	}
	if activity, ok := activityIdentifier(value); ok {
		id, err := c.internalSourceID(activity.target)
		return activity.wrap(id), err
	}
	return c.internalSourceID(value)
}

func (c *Codec) internalSourceID(value string) (string, error) {
	if raw, ok := strings.CutPrefix(value, publicPrefix); ok {
		kind, digest, known := sourceIdentifier(raw)
		if !known {
			return "", errPublicReference
		}
		block, _ := aes.NewCipher(deriveKey(c.identityKey, kind))
		block.Decrypt(digest, digest)
		return kind + hex.EncodeToString(digest), nil
	}
	if _, _, known := sourceIdentifier(value); known {
		return "", errPublicReference
	}
	return value, nil
}

// Daily activity keys embed a Catalog ID as the middle path component.
type activityReference struct {
	kind   string
	target string
	day    string
}

func activityIdentifier(value string) (activityReference, bool) {
	kind, suffix, ok := strings.Cut(value, "/")
	if !ok || (kind != "course" && kind != "teacher") {
		return activityReference{}, false
	}
	encoded, day, ok := strings.Cut(suffix, "/")
	if !ok || len(encoded) > 160 || len(day) != len(time.DateOnly) {
		return activityReference{}, false
	}
	plain, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil || len(plain) == 0 {
		return activityReference{}, false
	}
	if _, err = time.Parse(time.DateOnly, day); err != nil {
		return activityReference{}, false
	}
	return activityReference{kind: kind, target: string(plain), day: day}, true
}

func (a activityReference) wrap(id string) string {
	return a.kind + "/" + base64.RawURLEncoding.EncodeToString([]byte(id)) + "/" + a.day
}

func (c *Codec) externalCursor(scope, value string) string {
	if value == "" {
		return value
	}
	mac := hmac.New(sha256.New, c.cursorNonceKey)
	_, _ = mac.Write([]byte(scope))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(value))
	nonce := mac.Sum(nil)[:c.cursor.NonceSize()]
	return cursorPrefix + base64.RawURLEncoding.EncodeToString(c.cursor.Seal(nonce, nonce, []byte(value), []byte(scope)))
}

func (c *Codec) internalCursor(scope, value string) (string, error) {
	if value == "" {
		return "", nil
	}
	encoded, ok := strings.CutPrefix(value, cursorPrefix)
	if !ok || len(encoded) > 1<<16 {
		return "", errPublicReference
	}
	sealed, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil {
		return "", errPublicReference
	}
	nonceSize := c.cursor.NonceSize()
	if len(sealed) < nonceSize+c.cursor.Overhead() {
		return "", errPublicReference
	}
	plain, err := c.cursor.Open(nil, sealed[:nonceSize], sealed[nonceSize:], []byte(scope))
	if err != nil {
		return "", errPublicReference
	}
	return string(plain), nil
}
