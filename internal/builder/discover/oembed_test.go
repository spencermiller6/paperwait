package discover

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"
)

func TestProviderList(t *testing.T) {
	for link, want := range map[string]string{
		"https://youtu.be/_paEZi66Y4E":                "YouTube",
		"https://www.youtube.com/watch?v=_paEZi66Y4E": "YouTube",
		"https://vimeo.com/76979871":                  "Vimeo",
	} {
		if p, ok := provider(providers, link); !ok || p.Name != want {
			t.Errorf("provider(%q) = %q, %v; want %q", link, p.Name, ok, want)
		}
	}
	if p, ok := provider(providers, "https://example.com/post"); ok {
		t.Errorf("example.com matched %q", p.Name)
	}
}

// describeWith describes link with the provider list swapped for one
// sending links under the test server's /video/ to its /oembed.
func describeWith(t *testing.T, oembed http.HandlerFunc, link string) Page {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle("/oembed", oembed)
	mux.HandleFunc("/video/", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`<title> - Videos</title><meta name="description" content="Videos for everyone.">`))
	})
	mux.HandleFunc("/post", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`<title>A post</title>`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	saved := providers
	t.Cleanup(func() { providers = saved })
	providers = []oembedProvider{{Name: "Videos", Endpoint: srv.URL + "/oembed",
		Schemes: []*regexp.Regexp{schemePattern(srv.URL + "/video/*")}}}
	f := &Finder{Client: srv.Client(), UserAgent: "test"}
	page, err := f.Describe(context.Background(), srv.URL+link)
	if err != nil {
		t.Fatal(err)
	}
	return page
}

func TestDescribeOEmbed(t *testing.T) {
	var asked string
	page := describeWith(t, func(w http.ResponseWriter, r *http.Request) {
		asked = r.URL.Query().Get("url")
		json.NewEncoder(w).Encode(map[string]string{"title": " The  video ", "author_name": "Someone"})
	}, "/video/1")
	if want := (Page{Title: "The video", Site: "Videos"}); page != want {
		t.Errorf("got %+v, want %+v", page, want)
	}
	if asked == "" || asked[len(asked)-len("/video/1"):] != "/video/1" {
		t.Errorf("oEmbed was asked about %q", asked)
	}
}

func TestDescribeOEmbedFails(t *testing.T) {
	for name, answer := range map[string]http.HandlerFunc{
		"error":    func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) },
		"no title": func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"type":"video"}`)) },
	} {
		page := describeWith(t, answer, "/video/1")
		if want := (Page{Title: "- Videos", Description: "Videos for everyone."}); page != want {
			t.Errorf("%s: got %+v, want the page's own %+v", name, page, want)
		}
	}
}

func TestDescribeUnlisted(t *testing.T) {
	page := describeWith(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("oEmbed asked about a link not in the list")
	}, "/post")
	if want := (Page{Title: "A post"}); page != want {
		t.Errorf("got %+v, want %+v", page, want)
	}
}
