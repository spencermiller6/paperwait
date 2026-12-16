package textutil

import (
	"testing"
	"time"
)

func TestStripHTML(t *testing.T) {
	got := StripHTML(`<p>Hello <em>big</em>, world</p><script>x()</script><p>Two &amp; three</p>`)
	if want := "Hello big, world Two & three"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestTruncate(t *testing.T) {
	if got := Truncate("short", 10); got != "short" {
		t.Errorf("got %q", got)
	}
	if got := Truncate("the quick brown fox jumps", 12); got != "the quick…" {
		t.Errorf("got %q", got)
	}
}

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{"Morning Paper!": "morning-paper", "  ": "feed", "A/B": "a-b"} {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestWait(t *testing.T) {
	for d, want := range map[time.Duration]string{time.Second: "1 minute", time.Minute: "1 minute", 61 * time.Second: "2 minutes",
		90 * time.Minute: "90 minutes", 128 * time.Minute: "3 hours", 24 * time.Hour: "24 hours"} {
		if got := Wait(d); got != want {
			t.Errorf("Wait(%v) = %q, want %q", d, got, want)
		}
	}
}
