package fetch

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

func TestPublic(t *testing.T) {
	for ip, want := range map[string]bool{
		"93.184.215.14": true, "2606:2800:21f:cb07:6820:80da:af6b:8b2c": true, "::ffff:93.184.215.14": true,
		"127.0.0.1": false, "::1": false, "::ffff:127.0.0.1": false, "0.0.0.0": false, "::": false,
		"10.1.2.3": false, "172.16.0.1": false, "192.168.1.1": false, "fd00::1": false, "100.64.0.1": false,
		"169.254.169.254": false, "fe80::1": false, "224.0.0.1": false, "255.255.255.255": false,
		"64:ff9b::7f00:1": false, "2002:7f00:1::": false, "::127.0.0.1": false,
	} {
		if got := public(netip.MustParseAddr(ip)); got != want {
			t.Errorf("public(%s) = %v, want %v", ip, got, want)
		}
	}
}

func TestOnlyTrustedPrivateServers(t *testing.T) {
	inside := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer inside.Close()
	trusted := httptest.NewServer(http.RedirectHandler(inside.URL, http.StatusFound))
	defer trusted.Close()

	// By address, by a name that leads there, and by a redirect.
	client := New("", trusted.URL).Client
	for _, u := range []string{inside.URL, strings.Replace(inside.URL, "127.0.0.1", "localhost", 1), trusted.URL} {
		if resp, err := client.Get(u); !errors.Is(err, ErrPrivate) {
			t.Errorf("%s: got %v, %v, want ErrPrivate", u, resp, err)
		}
	}
	if resp, err := New(inside.URL + "/").Client.Get(inside.URL + "/feed"); err != nil || resp.StatusCode != http.StatusOK {
		t.Errorf("a trusted server: got %v, %v", resp, err)
	}
}
