package mcpauth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

func validRedirectURI(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Fragment != "" || u.Host == "" || u.User != nil {
		return false
	}
	if strings.EqualFold(u.Scheme, "https") {
		return true
	}
	if !strings.EqualFold(u.Scheme, "http") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

func fetchClientMetadata(ctx context.Context, rawURL string) (*Client, error) {
	if !safePublicHTTPSURL(rawURL) {
		return nil, fmt.Errorf("%w: client metadata must use a public HTTPS URL", ErrInvalidClient)
	}
	tr := &http.Transport{DialContext: safeDialContext, DisableKeepAlives: true}
	hc := &http.Client{
		Transport: tr,
		Timeout:   8 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 || !safePublicHTTPSURL(req.URL.String()) {
				return fmt.Errorf("unsafe client metadata redirect")
			}
			return nil
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, ErrInvalidClient
	}
	req.Header.Set("Accept", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: fetch client metadata: %v", ErrInvalidClient, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: client metadata returned HTTP %d", ErrInvalidClient, resp.StatusCode)
	}
	var doc struct {
		ClientID                          string   `json:"client_id"`
		ClientName                        string   `json:"client_name"`
		RedirectURIs                      []string `json:"redirect_uris"`
		TokenEndpointAuthMethod           string   `json:"token_endpoint_auth_method"`
		TokenEndpointAuthMethodsSupported []string `json:"token_endpoint_auth_methods_supported"`
	}
	dec := json.NewDecoder(io.LimitReader(resp.Body, 64<<10))
	if err := dec.Decode(&doc); err != nil || doc.ClientID != rawURL {
		return nil, fmt.Errorf("%w: malformed client metadata document", ErrInvalidClient)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("%w: malformed client metadata document", ErrInvalidClient)
	}
	if !supportsPublicTokenExchange(doc.TokenEndpointAuthMethod, doc.TokenEndpointAuthMethodsSupported) ||
		validateRegistration(doc.ClientName, doc.RedirectURIs) != nil {
		return nil, fmt.Errorf("%w: unsupported client metadata", ErrInvalidClient)
	}
	doc.ClientName = strings.TrimSpace(doc.ClientName)
	if doc.ClientName == "" {
		doc.ClientName = "MCP client"
	}
	return &Client{ID: rawURL, Name: doc.ClientName, RedirectURIs: doc.RedirectURIs, MetadataURL: rawURL, TokenAuthMode: "none"}, nil
}

// During the CIMD transition clients may publish a plural capability list and
// retain the singular field as a legacy preference. FileYard's token endpoint is
// a public-client endpoint, so accepting the document only requires that the
// client can use "none"; an unsupported legacy preference does not erase that
// intersection.
func supportsPublicTokenExchange(preferred string, supported []string) bool {
	if len(supported) > 0 {
		for _, method := range supported {
			if method == "none" {
				return true
			}
		}
		return false
	}
	return preferred == "" || preferred == "none"
}

func safePublicHTTPSURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && strings.EqualFold(u.Scheme, "https") && u.Hostname() != "" && u.User == nil && u.Fragment == ""
}

func safeDialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
	if err != nil || len(ips) == 0 {
		return nil, fmt.Errorf("resolve client metadata host: %w", err)
	}
	for _, ip := range ips {
		if !publicIP(ip) {
			return nil, fmt.Errorf("client metadata host resolves to a private address")
		}
	}
	d := net.Dialer{Timeout: 5 * time.Second}
	return d.DialContext(ctx, network, net.JoinHostPort(ips[0].String(), port))
}

func publicIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return false
	}
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() || addr.IsPrivate() || addr.IsLoopback() || addr.IsLinkLocalUnicast() {
		return false
	}
	for _, prefix := range nonPublicPrefixes {
		if prefix.Contains(addr) {
			return false
		}
	}
	return true
}

// net.IP.IsPrivate intentionally does not include all special-use networks.
// Refuse those too so a client metadata URL cannot become an SSRF bridge to a
// carrier network, benchmark appliance, or address that may gain local meaning.
var nonPublicPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001:db8::/32"),
}
