package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"myfeed/internal/store"
)

func newServer(t *testing.T) (*Server, *store.Store) {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return &Server{Store: st, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}, st
}

func get(t *testing.T, h http.Handler, path string) (int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	return rec.Code, rec.Body.String()
}

func TestEditions(t *testing.T) {
	ctx := context.Background()
	s, st := newServer(t)
	h := s.Handler()

	if code, body := get(t, h, "/"); code != 200 || !strings.Contains(body, "No editions yet") {
		t.Errorf("empty index: code=%d body=%q", code, body)
	}

	f, _ := st.CreateFeed(ctx, "Morning <Post>", "", "UTC")
	path := filepath.Join(t.TempDir(), "edition.html")
	os.WriteFile(path, []byte("<h1>the paper</h1>"), 0o644)
	if err := st.RecordDelivery(ctx, f.ID, path, nil); err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(t.TempDir(), "deleted.html")
	if err := st.RecordDelivery(ctx, f.ID, gone, nil); err != nil {
		t.Fatal(err)
	}
	ds, _ := st.ListDeliveries(ctx, 10)

	code, body := get(t, h, "/")
	if code != 200 || !strings.Contains(body, "/editions/") {
		t.Errorf("index: code=%d body=%q", code, body)
	}
	if !strings.Contains(body, "Morning &lt;Post&gt;") {
		t.Error("feed name should be HTML-escaped on the index")
	}

	if code, body := get(t, h, "/editions/"+itoa(ds[1].ID)); code != 200 || body != "<h1>the paper</h1>" {
		t.Errorf("edition: code=%d body=%q", code, body)
	}
	if code, _ := get(t, h, "/editions/"+itoa(ds[0].ID)); code != http.StatusGone {
		t.Errorf("deleted file: code=%d, want 410", code)
	}
	for _, p := range []string{"/editions/999", "/editions/abc", "/nope"} {
		if code, _ := get(t, h, p); code != 404 {
			t.Errorf("%s: code=%d, want 404", p, code)
		}
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
