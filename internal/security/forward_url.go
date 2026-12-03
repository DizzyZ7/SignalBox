package security

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strings"
)

var ErrPrivateForwardURL = errors.New("forward_url points to a private or local network address")

func ValidateForwardURL(raw string, allowPrivateNetworks bool) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return errors.New("forward_url is empty")
	}
	if len(trimmed) > 2000 {
		return errors.New("forward_url must be shorter than 2000 characters")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return errors.New("forward_url is invalid")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return errors.New("forward_url must start with http:// or https://")
	}
	if parsed.User != nil {
		return errors.New("forward_url must not contain user info")
	}
	host := strings.TrimSpace(parsed.Hostname())
	if host == "" {
		return errors.New("forward_url host is required")
	}
	if !allowPrivateNetworks {
		if isLocalHostname(host) {
			return ErrPrivateForwardURL
		}
		if ip, err := netip.ParseAddr(host); err == nil && isPrivateNetworkAddress(ip) {
			return ErrPrivateForwardURL
		}
	}
	return nil
}

func ValidateResolvedForwardHost(ctx context.Context, host string, allowPrivateNetworks bool) error {
	if strings.TrimSpace(host) == "" {
		return errors.New("forward_url host is required")
	}
	if allowPrivateNetworks {
		return nil
	}
	_, err := resolveForwardIPs(ctx, strings.TrimSpace(host), net.DefaultResolver.LookupIPAddr)
	return err
}

func isLocalHostname(host string) bool {
	normalized := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	return normalized == "localhost" || strings.HasSuffix(normalized, ".localhost") || strings.HasSuffix(normalized, ".local")
}

// Deny special-purpose networks, including ranges that IsGlobalUnicast alone
// accepts. IPv6 is restricted to global unicast 2000::/3, excluding transition
// and special-purpose ranges. Unmap IPv4-mapped IPv6 before checking.
var blockedForwardPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("168.63.129.16/32"),
	netip.MustParsePrefix("2001::/23"), netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("3fff::/20"),
}
var globalIPv6 = netip.MustParsePrefix("2000::/3")

func isPrivateNetworkAddress(addr netip.Addr) bool {
	if !addr.IsValid() || addr.Zone() != "" {
		return true
	}
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() || addr.IsPrivate() || (addr.Is6() && !globalIPv6.Contains(addr)) {
		return true
	}
	for _, prefix := range blockedForwardPrefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

type forwardLookup func(context.Context, string) ([]net.IPAddr, error)

func resolveForwardIPs(ctx context.Context, host string, lookup forwardLookup) ([]netip.Addr, error) {
	if isLocalHostname(host) {
		return nil, ErrPrivateForwardURL
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if isPrivateNetworkAddress(ip) {
			return nil, ErrPrivateForwardURL
		}
		return []netip.Addr{ip.Unmap()}, nil
	}
	ips, err := lookup(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("resolve forward_url host failed: %w", err)
	}
	if len(ips) == 0 {
		return nil, errors.New("resolve forward_url host returned no addresses")
	}
	result := make([]netip.Addr, 0, len(ips))
	for _, item := range ips {
		addr, ok := netip.AddrFromSlice(item.IP)
		if !ok || item.Zone != "" || isPrivateNetworkAddress(addr) {
			return nil, ErrPrivateForwardURL
		}
		result = append(result, addr.Unmap())
	}
	return result, nil
}
