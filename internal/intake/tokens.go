package intake

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"strings"
)

// Device tokens: "cap_" + 43 base64url characters (32 random bytes). The
// prefix makes a leaked token easy to recognise (and to grep for); only the
// SHA-256 is stored. A 256-bit random token needs no slow hash: there is
// nothing to brute-force.
const tokenPrefix = "cap_"

func NewToken() (token string, hash []byte, hint string) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand doesn't fail on supported platforms
	}
	token = tokenPrefix + base64.RawURLEncoding.EncodeToString(b)
	return token, HashToken(token), token[len(token)-4:]
}

func HashToken(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}

// wellFormed rejects junk before it costs a database lookup.
func wellFormed(token string) bool {
	if !strings.HasPrefix(token, tokenPrefix) || len(token) != len(tokenPrefix)+43 {
		return false
	}
	_, err := base64.RawURLEncoding.DecodeString(token[len(tokenPrefix):])
	return err == nil
}
