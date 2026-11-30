package twofactor

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestCheck(t *testing.T) {
	k, err := New("me@example.com")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	step := now.Unix() / 30
	for _, tc := range []struct {
		name string
		at   time.Time
		last int64
		want int64
		err  error
	}{
		{"now", now, 0, step, nil},
		{"spaced out", now, 0, step, nil},
		{"30s slow", now.Add(-30 * time.Second), 0, step - 1, nil},
		{"30s fast", now.Add(30 * time.Second), 0, step + 1, nil},
		{"used", now, step, 0, ErrUsed},
		{"older than used", now.Add(-30 * time.Second), step, 0, ErrUsed},
		{"too old", now.Add(-90 * time.Second), 0, 0, errWrong},
	} {
		code := Code(k.Secret(), tc.at)
		if tc.name == "spaced out" {
			code = code[:3] + " " + code[3:]
		}
		got, err := Check(k.Secret(), code, tc.last, now)
		if got != tc.want || !errors.Is(err, tc.err) {
			t.Errorf("%s: got %d, %v; want %d, %v", tc.name, got, err, tc.want, tc.err)
		}
	}
	for _, code := range []string{"", "12345", "abcdef"} {
		if _, err := Check(k.Secret(), code, 0, now); !Wrong(err) {
			t.Errorf("code %q: got %v, want a wrong code", code, err)
		}
	}
}

func TestQR(t *testing.T) {
	k, err := New("me@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(k.URL(), "secret="+k.Secret()) || !strings.Contains(k.URL(), "issuer=paperwait") {
		t.Errorf("URL %q doesn't hold the secret and issuer", k.URL())
	}
	if uri, err := k.QRDataURI(); err != nil || !strings.HasPrefix(uri, "data:image/png;base64,") {
		t.Errorf("QRDataURI: got %.40q, %v", uri, err)
	}
	if text, err := k.QRText(); err != nil || !strings.Contains(text, "█") {
		t.Errorf("QRText: got %v", err)
	}
}

func TestBackupCodes(t *testing.T) {
	codes, hashes := NewBackupCodes()
	if len(codes) != BackupCodes || len(hashes) != BackupCodes {
		t.Fatalf("got %d codes, %d hashes", len(codes), len(hashes))
	}
	seen := map[string]bool{}
	for i, c := range codes {
		h, ok := HashBackupCode(c)
		if !ok || h != hashes[i] || seen[c] {
			t.Errorf("code %q: hash %v, or a repeat", c, ok)
		}
		seen[c] = true
	}
	want, _ := HashBackupCode("0bcde-11111")
	for _, typed := range []string{"0BCDE-11111", " obcde 1il11 ", "0bcde11111"} {
		if h, ok := HashBackupCode(typed); !ok || h != want {
			t.Errorf("%q doesn't hash as 0bcde-11111", typed)
		}
	}
	for _, typed := range []string{"123456", "abcde-1234", "abcde-1234u"} {
		if _, ok := HashBackupCode(typed); ok {
			t.Errorf("%q looks like a backup code", typed)
		}
	}
}

func TestVerify(t *testing.T) {
	k, _ := New("me@example.com")
	now := time.Now()
	hash, _ := HashBackupCode("abcde-12345")
	left := map[string]bool{hash: true}
	var last int64
	useStep := func(step int64) (bool, error) {
		if step <= last {
			return false, nil
		}
		last = step
		return true, nil
	}
	useBackup := func(h string) (bool, error) {
		ok := left[h]
		delete(left, h)
		return ok, nil
	}
	if backup, err := Verify(k.Secret(), Code(k.Secret(), now), 0, now, useStep, useBackup); backup || err != nil {
		t.Fatalf("app code: got %v, %v", backup, err)
	}
	if _, err := Verify(k.Secret(), Code(k.Secret(), now), 0, now, useStep, useBackup); !errors.Is(err, ErrUsed) {
		t.Fatalf("app code again: got %v", err)
	}
	if backup, err := Verify(k.Secret(), "abcde-12345", last, now, useStep, useBackup); !backup || err != nil {
		t.Fatalf("backup code: got %v, %v", backup, err)
	}
	if _, err := Verify(k.Secret(), "abcde-12345", last, now, useStep, useBackup); !Wrong(err) {
		t.Fatalf("backup code again: got %v", err)
	}
}
