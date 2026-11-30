// Package twofactor is two-factor login by TOTP: the six-digit codes an
// authenticator app makes, a new one every 30 seconds, from a secret it's
// given once by a QR code. Accounts may turn it on; admins always have it.
// Each also gets backup codes, each good once in place of a code from the
// app, for when the app isn't to hand.
package twofactor

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"image/png"
	"strings"
	"time"

	"github.com/boombuler/barcode/qr"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
)

// Issuer is what authenticator apps call the site the codes are for.
const Issuer = "paperwait"

// period is how long each code lasts.
const period = 30 * time.Second

// A Key is a new secret, for the account or admin it was made for.
type Key struct{ key *otp.Key }

// New makes a secret for name, the email or admin name an authenticator app
// shows beside its codes.
func New(name string) (Key, error) {
	k, err := totp.Generate(totp.GenerateOpts{Issuer: Issuer, AccountName: name})
	return Key{k}, err
}

// Secret is the secret, to keep, and to type into an app that can't scan
// the QR code.
func (k Key) Secret() string { return k.key.Secret() }

// URL is the otpauth:// address the QR code holds.
func (k Key) URL() string { return k.key.URL() }

// QRDataURI is the QR code as a PNG data: address, for an <img>.
func (k Key) QRDataURI() (string, error) {
	img, err := k.key.Image(240, 240)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return "", err
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}

// QRText is the QR code drawn in text, two rows of it to a line, for a
// terminal with light text on a dark background.
func (k Key) QRText() (string, error) {
	code, err := qr.Encode(k.URL(), qr.M, qr.Auto)
	if err != nil {
		return "", err
	}
	size := code.Bounds().Dx()
	const quiet = 2 // the blank margin scanners need
	dark := func(x, y int) bool {
		x, y = x-quiet, y-quiet
		if x < 0 || y < 0 || x >= size || y >= size {
			return false
		}
		r, _, _, _ := code.At(x, y).RGBA()
		return r == 0
	}
	// Light modules are drawn as blocks, in the terminal's light text.
	var b strings.Builder
	for y := 0; y < size+2*quiet; y += 2 {
		for x := 0; x < size+2*quiet; x++ {
			top, bottom := !dark(x, y), !dark(x, y+1)
			switch {
			case top && bottom:
				b.WriteString("█")
			case top:
				b.WriteString("▀")
			case bottom:
				b.WriteString("▄")
			default:
				b.WriteString(" ")
			}
		}
		b.WriteString("\n")
	}
	return b.String(), nil
}

// ErrUsed is a right code that was used already, or is older than one that was.
var ErrUsed = errors.New("that code was used already; wait for the next one")

// Check reports whether code is the secret's at now, or 30 seconds either
// side to allow for a clock that's off. It returns the code's time step,
// which must be later than last, the step of the code used before, so no
// code works twice.
func Check(secret, code string, last int64, now time.Time) (int64, error) {
	code = strings.Join(strings.Fields(code), "")
	if len(code) != 6 {
		return 0, errWrong
	}
	step := now.Unix() / int64(period.Seconds())
	for _, s := range []int64{step, step - 1, step + 1} {
		want, err := totp.GenerateCodeCustom(secret, time.Unix(s*int64(period.Seconds()), 0), totp.ValidateOpts{
			Period: uint(period.Seconds()), Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
		if err != nil {
			return 0, err
		}
		if subtle.ConstantTimeCompare([]byte(want), []byte(code)) == 1 {
			if s <= last {
				return 0, ErrUsed
			}
			return s, nil
		}
	}
	return 0, errWrong
}

var errWrong = errors.New("that isn't the right code")

// Wrong reports whether err is Check's for a code that isn't the secret's.
func Wrong(err error) bool { return errors.Is(err, errWrong) }

// Code is the secret's code at t, for tests.
func Code(secret string, t time.Time) string {
	c, _ := totp.GenerateCode(secret, t)
	return c
}

// BackupCodes is how many backup codes are made at a time.
const BackupCodes = 10

// backupAlphabet is Crockford's base 32, without letters easily mistaken for others.
const backupAlphabet = "0123456789abcdefghjkmnpqrstvwxyz"

// NewBackupCodes makes BackupCodes backup codes, such as "4k7pd-xq2mc", to
// show once, and their hashes, to keep.
func NewBackupCodes() (codes, hashes []string) {
	for range BackupCodes {
		b := make([]byte, 10)
		rand.Read(b)
		for i := range b {
			b[i] = backupAlphabet[b[i]%32] // 256 is a multiple of 32, so each is as likely
		}
		code := string(b[:5]) + "-" + string(b[5:])
		codes = append(codes, code)
		h, _ := HashBackupCode(code)
		hashes = append(hashes, h)
	}
	return codes, hashes
}

// HashBackupCode returns the hash of the backup code typed as input,
// ignoring case, spaces and dashes, and whether input looks like one.
func HashBackupCode(input string) (string, bool) {
	input = strings.NewReplacer(" ", "", "-", "", "o", "0", "i", "1", "l", "1").Replace(strings.ToLower(input))
	if len(input) != 10 || strings.Trim(input, backupAlphabet) != "" {
		return "", false
	}
	sum := sha256.Sum256([]byte(input))
	return hex.EncodeToString(sum[:]), true
}

// Verify checks input as a code from the secret, whose last code used was
// at step last, or else as a backup code. useStep records the step of a
// right code, reporting false if it was used already; useBackup spends the
// backup code with a hash, reporting false if there's none. It returns
// whether a backup code was used, and an error for which Wrong is true, or
// ErrUsed, if input wasn't a code it could use.
func Verify(secret, input string, last int64, now time.Time, useStep func(int64) (bool, error),
	useBackup func(string) (bool, error)) (backup bool, err error) {
	if hash, ok := HashBackupCode(input); ok {
		ok, err := useBackup(hash)
		if err == nil && !ok {
			err = errWrong
		}
		return err == nil, err
	}
	step, err := Check(secret, input, last, now)
	if err != nil {
		return false, err
	}
	fresh, err := useStep(step)
	if err == nil && !fresh {
		err = ErrUsed
	}
	return false, err
}
