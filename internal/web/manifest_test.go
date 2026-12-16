package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"paperwait/internal/store"
)

func TestManifestWithoutLogin(t *testing.T) {
	s, _ := newServer(t)
	h := s.handler // signed out

	r := get(t, h, "/manifest.webmanifest")
	if r.code != http.StatusOK {
		t.Fatalf("manifest while signed out: got %d, want 200", r.code)
	}
	var m struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		Icons []struct{ Src string }
		Share struct {
			Action string            `json:"action"`
			Method string            `json:"method"`
			Params map[string]string `json:"params"`
		} `json:"share_target"`
	}
	if err := json.Unmarshal([]byte(r.body), &m); err != nil {
		t.Fatal(err)
	}
	if m.ID != "/" || m.Name != "Paperwait" || m.Share.Action != "/add" || m.Share.Method != "GET" ||
		m.Share.Params["url"] != "url" || m.Share.Params["text"] != "text" || len(m.Icons) == 0 {
		t.Fatalf("manifest: %s", r.body)
	}
	for _, icon := range m.Icons {
		req := get(t, h, icon.Src)
		if req.code != http.StatusOK || !strings.HasPrefix(req.body, "\x89PNG") {
			t.Errorf("icon %s while signed out: got %d", icon.Src, req.code)
		}
	}
	for path, starts := range map[string]string{"favicon.svg": "<svg", "apple-touch-icon.png": "\x89PNG", "durandus.woff2": "wOF2"} {
		if r = get(t, h, "/static/"+path); r.code != http.StatusOK || !strings.HasPrefix(r.body, starts) {
			t.Errorf("%s while signed out: got %d", path, r.code)
		}
	}
	if r = get(t, h, "/static/nothing.png"); r.code != http.StatusNotFound {
		t.Errorf("missing static file: got %d, want 404", r.code)
	}
	// Everything else still needs signing in.
	if r = get(t, h, "/"); r.code != http.StatusSeeOther {
		t.Errorf("front page while signed out: got %d, want a redirect", r.code)
	}
	r = get(t, h, "/login")
	for _, link := range []string{`rel="manifest" href="/manifest.webmanifest"`, `rel="icon" href="/static/favicon.svg"`,
		`rel="apple-touch-icon" href="/static/apple-touch-icon.png"`} {
		if !strings.Contains(r.body, "<link "+link) {
			t.Errorf("pages don't have the link %s", link)
		}
	}
}

func TestCopyAddress(t *testing.T) {
	s, st := newServer(t)
	ctx := context.Background()
	s.Builder.KTN = "https://ktn.example"
	f, _ := st.CreateFeed(ctx, "Morning", "0 6 * * *")
	if _, err := st.AddSource(ctx, f.ID, store.SourceFields{URL: "https://ktn.example/feeds/abc123.xml", Title: "Letters"}); err != nil {
		t.Fatal(err)
	}
	src, err := s.sourceByURL(nil, f, "https://ktn.example/feeds/abc123.xml")
	if err != nil {
		t.Fatal(err)
	}
	r := get(t, s.Handler(), fmt.Sprintf("/feeds/%d/sources/%d", f.ID, src.ID))
	if !strings.Contains(r.body, `data-copy="abc123@ktn.example" hidden>Copy</button>`) {
		t.Fatal("the email source page has no Copy button for its address")
	}
}
