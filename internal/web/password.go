package web

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/crypto/argon2"
)

// Passwords are hashed with argon2id (RFC 9106's second recommended
// setting, with memory kept modest for a Raspberry Pi) and stored in the PHC
// string format, so the parameters can be raised later without breaking
// existing hashes.
const (
	argonTime    = 3
	argonMemory  = 64 * 1024 // KiB
	argonThreads = 2
	argonKeyLen  = 32
	saltLen      = 16

	MinPasswordLen = 12
	MaxPasswordLen = 256 // bytes; argon2 takes any length, this caps the work per attempt
)

var ErrBadHash = errors.New("unreadable password hash")

// ErrBusy: too many other passwords were being checked to get to this one.
var ErrBusy = errors.New("too many sign-ins at once")

// Each hash takes 64 MiB, and the memory of the one before may not be free
// yet when the next starts, so they run one at a time: that keeps a burst of
// sign-ins inside the pod's memory limit. A hash already uses two threads and
// more than the pod's CPU, so running them side by side would not be faster.
var (
	hashing  = make(chan struct{}, 1)
	hashWait = 15 * time.Second
)

// idKey is argon2.IDKey, in turn.
func idKey(ctx context.Context, pw, salt []byte, t, m uint32, p uint8, n uint32) ([]byte, error) {
	wait := time.NewTimer(hashWait)
	defer wait.Stop()
	select {
	case hashing <- struct{}{}:
	case <-wait.C:
		return nil, ErrBusy
	case <-ctx.Done():
		return nil, ErrBusy
	}
	defer func() { <-hashing }()
	return argon2.IDKey(pw, salt, t, m, p, n), nil
}

func HashPassword(ctx context.Context, pw string) (string, error) {
	if err := CheckNewPassword(pw); err != nil {
		return "", err
	}
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key, err := idKey(ctx, []byte(pw), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	if err != nil {
		return "", err
	}
	b64 := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, argonMemory, argonTime, argonThreads, b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

// CheckNewPassword: long enough, not absurdly long.
func CheckNewPassword(pw string) error {
	switch {
	case len([]rune(pw)) < MinPasswordLen:
		return fmt.Errorf("a password needs at least %d characters", MinPasswordLen)
	case len(pw) > MaxPasswordLen:
		return fmt.Errorf("a password can be at most %d bytes", MaxPasswordLen)
	}
	return nil
}

// VerifyPassword compares in constant time. ErrBusy: pw wasn't checked.
func VerifyPassword(ctx context.Context, encoded, pw string) (bool, error) {
	if len(pw) > MaxPasswordLen {
		return false, nil
	}
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false, ErrBadHash
	}
	var v int
	var m uint32
	var t uint32
	var p uint8
	if _, err := fmt.Sscanf(parts[2], "v=%d", &v); err != nil || v != argon2.Version {
		return false, ErrBadHash
	}
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &m, &t, &p); err != nil || m == 0 || t == 0 || p == 0 || m > 256*1024 || t > 20 {
		return false, ErrBadHash
	}
	b64 := base64.RawStdEncoding
	salt, err1 := b64.DecodeString(parts[4])
	want, err2 := b64.DecodeString(parts[5])
	if err1 != nil || err2 != nil || len(want) == 0 {
		return false, ErrBadHash
	}
	got, err := idKey(ctx, []byte(pw), salt, t, m, p, uint32(len(want)))
	if err != nil {
		return false, err
	}
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}

// dummyHash is checked when the username is unknown, so a wrong username
// takes as long as a wrong password. It is written out because making it at
// start would cost every start, and every command, the time and the 64 MiB of
// a hash. A test checks that it has the parameters above.
const (
	dummyPassword = "not a real password, only for timing"
	dummyHash     = "$argon2id$v=19$m=65536,t=3,p=2$SaHCcB5Vr4w9N5WuljWGVQ$JFVH5QeX1u4JelsxtJd/+zRao/p4DexRQ8i1eu+wMQs"
)
