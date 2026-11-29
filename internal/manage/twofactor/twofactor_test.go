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
