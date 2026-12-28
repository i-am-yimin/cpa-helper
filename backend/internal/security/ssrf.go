package security

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

var (
	ErrUnsafeOutboundURL = errors.New("outbound URL is not allowed")
)

// ValidateExternalURL verifies that an admin-supplied external sync URL uses http(s)
// and does not target loopback, link-local, cloud metadata, or private RFC1918/ULA networks.
// When viaTrustedProxy is true, DNS resolution checks are skipped because traffic routes through
// the explicitly configured proxy, though literal private/metadata IP hosts are still rejected.
func ValidateExternalURL(ctx context.Context, rawURL string, viaTrustedProxy bool) error {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return fmt.Errorf("%w: invalid URL", ErrUnsafeOutboundURL)
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "https" && scheme != "http" {
		return fmt.Errorf("%w: only http/https schemes are permitted", ErrUnsafeOutboundURL)
	}
	host := strings.TrimSpace(parsed.Hostname())
	if host == "" {
		return fmt.Errorf("%w: missing host", ErrUnsafeOutboundURL)
	}
	lowerHost := strings.ToLower(host)
	if lowerHost == "metadata.google.internal" || strings.HasSuffix(lowerHost, ".metadata.google.internal") {
		return fmt.Errorf("%w: cloud metadata host is blocked", ErrUnsafeOutboundURL)
	}
	if !viaTrustedProxy && (lowerHost == "localhost" || strings.HasSuffix(lowerHost, ".localhost") || strings.HasSuffix(lowerHost, ".internal")) {
		return fmt.Errorf("%w: local/internal host is blocked", ErrUnsafeOutboundURL)
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if isAlwaysBlockedAddr(addr) || (!viaTrustedProxy && isBlockedAddr(addr)) {
			return fmt.Errorf("%w: private or link-local IP is blocked", ErrUnsafeOutboundURL)
		}
		return nil
	}
	if viaTrustedProxy {
		return nil
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupNetIP(lookupCtx, "ip", host)
	if err != nil {
		// Allow caller's HTTP client to surface network/DNS errors cleanly if DNS is temporarily offline,
		// while still rejecting any resolved private address.
		return nil
	}
	for _, addr := range addrs {
		if isBlockedAddr(addr) {
			return fmt.Errorf("%w: host resolves to private or link-local IP", ErrUnsafeOutboundURL)
		}
	}
	return nil
}

// SafeRedirectChecker returns an http.Client CheckRedirect callback that re-validates every hop
// against SSRF rules and caps redirect chains at 5 hops.
func SafeRedirectChecker(viaTrustedProxy bool) func(req *http.Request, via []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return fmt.Errorf("%w: too many redirects", ErrUnsafeOutboundURL)
		}
		return ValidateExternalURL(req.Context(), req.URL.String(), viaTrustedProxy)
	}
}

func isAlwaysBlockedAddr(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsValid() {
		return true
	}
	return addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified()
}

func isBlockedAddr(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsValid() {
		return true
	}
	if addr.IsLoopback() || addr.IsPrivate() || isAlwaysBlockedAddr(addr) {
		return true
	}
	// Block CGNAT 100.64.0.0/10 (RFC 6598).
	cgnat := netip.MustParsePrefix("100.64.0.0/10")
	return cgnat.Contains(addr)
}
