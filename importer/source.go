package importer

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"syscall"
	"time"
)

// ErrSourceNotAllowed is returned for import sources that are no public web address.
var ErrSourceNotAllowed = errors.New("import source not allowed")

// CheckRemoteSource accepts http and https addresses only. It is meant for addresses given by a client; files uploaded
// with the request are stored by the service itself and read from disk.
func CheckRemoteSource(source string) error {
	u, err := url.Parse(source)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return fmt.Errorf("%w: please give an http(s) address or upload the file", ErrSourceNotAllowed)
	}
	return nil
}

func isRemoteSource(source string) bool {
	source = strings.ToLower(source)
	return strings.HasPrefix(source, "http://") || strings.HasPrefix(source, "https://")
}

// sourceClient downloads import files. Every address it connects to, also after a redirect, has to be public.
// SR_IMPORT_ALLOW_PRIVATE_URLS=true switches that off, for local development.
var sourceClient = newSourceClient()

func newSourceClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = (&net.Dialer{Timeout: 15 * time.Second, Control: allowPublicOnly}).DialContext
	return &http.Client{Transport: transport, Timeout: 2 * time.Minute}
}

func allowPublicOnly(_, address string, _ syscall.RawConn) error {
	if os.Getenv("SR_IMPORT_ALLOW_PRIVATE_URLS") == "true" {
		return nil
	}
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("%w: %s", ErrSourceNotAllowed, address)
	}
	ip := ap.Addr().Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || sharedAddressSpace.Contains(ip) {
		return fmt.Errorf("%w: not a public address", ErrSourceNotAllowed)
	}
	return nil
}

var sharedAddressSpace = netip.MustParsePrefix("100.64.0.0/10")
