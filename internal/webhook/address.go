package webhook

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"syscall"
	"time"
)

var errPrivate = errors.New("the address is not on the public internet")

// special are the ranges in the public space that lead elsewhere, or nowhere.
var special = func() (list []netip.Prefix) {
	for _, s := range []string{
		"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
		// Teredo and others, documentation, and 6to4, which holds an IPv4 address.
		"2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20",
	} {
		list = append(list, netip.MustParsePrefix(s))
	}
	return list
}()

var globalIPv6 = netip.MustParsePrefix("2000::/3")

// public reports whether an address is on the internet, and not in a private
// network, on this machine, or the metadata of a cloud.
func public(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsGlobalUnicast() || a.IsPrivate() || a.Is6() && !globalIPv6.Contains(a) {
		return false
	}
	for _, p := range special {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

// checkHost finds what is wrong before anything is sent. Names are looked up
// only then, by refusePrivate.
func checkHost(host string) error {
	if a, err := netip.ParseAddr(host); err == nil && !public(a) || strings.EqualFold(host, "localhost") {
		return errPrivate
	}
	return nil
}

// refusePrivate is called with the address that is about to be connected to,
// after the name was looked up. So a name cannot change in between.
func refusePrivate(_, address string, _ syscall.RawConn) error {
	a, err := netip.ParseAddrPort(address)
	if err != nil || !public(a.Addr()) {
		return errPrivate
	}
	return nil
}

func newClient(control func(network, address string, c syscall.RawConn) error) *http.Client {
	d := &net.Dialer{Timeout: 5 * time.Second, Control: control}
	return &http.Client{
		Timeout: 15 * time.Second,
		// No proxy: the address of the proxy would be checked instead.
		Transport: &http.Transport{DialContext: d.DialContext, TLSHandshakeTimeout: 5 * time.Second, ForceAttemptHTTP2: true,
			MaxIdleConns: 4, IdleConnTimeout: 30 * time.Second},
		// A redirect is an answer that is not 2xx.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}
