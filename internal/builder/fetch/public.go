package fetch

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"syscall"
	"time"
)

// Source URLs come from whoever has an account, but it's the server that
// fetches them, and it can reach what they can't: programs listening on
// itself or its own network. So only public addresses are connected to.

// ErrPrivate is the error for an address that isn't public.
var ErrPrivate = errors.New("that's a private address, which Paperwait doesn't fetch from")

// notPublic are the ranges for special uses that netip has no method for.
var notPublic = func() []netip.Prefix {
	var out []netip.Prefix
	for _, p := range []string{
		"0.0.0.0/8",      // this network
		"100.64.0.0/10",  // shared by a provider's customers, and Tailscale
		"192.0.0.0/24",   // protocol assignments
		"198.18.0.0/15",  // benchmarks
		"240.0.0.0/4",    // reserved, and broadcast
		"::/96",          // IPv4 addresses written as IPv6, in an old form
		"64:ff9b::/96",   // IPv4 addresses through NAT64
		"64:ff9b:1::/48", // the same, within a network
		"2002::/16",      // IPv4 addresses through 6to4
		"fec0::/10",      // private, in an old form
	} {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
}()

// public reports whether ip is an address on the internet.
func public(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return false
	}
	for _, p := range notPublic {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

// publicOnly is a net.Dialer's Control, which runs once a name has been
// looked up, for each address about to be connected to. Checking there
// covers redirects, and names that lead to private addresses.
func publicOnly(_, address string, _ syscall.RawConn) error {
	to, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}
	if !public(to.Addr()) {
		return ErrPrivate
	}
	return nil
}

// transport connects only to public addresses, and to the servers at the
// URLs in trusted, wherever they are.
func transport(trusted []string) *http.Transport {
	servers := map[string]bool{}
	for _, raw := range trusted {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			continue
		}
		port := u.Port()
		if port == "" {
			port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
		}
		servers[net.JoinHostPort(u.Hostname(), port)] = true
	}
	anywhere := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	guarded := *anywhere
	guarded.Control = publicOnly
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if servers[address] {
			return anywhere.DialContext(ctx, network, address)
		}
		return guarded.DialContext(ctx, network, address)
	}
	return t
}
