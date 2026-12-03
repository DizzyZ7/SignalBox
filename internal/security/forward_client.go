package security

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"
)

type forwardDial func(context.Context, string, string) (net.Conn, error)

// NewForwardHTTPClient is for untrusted webhook destinations only. Never use
// the shared default transport: it honors proxy environment variables and
// resolves names again after a separate validation. The transport below
// validates each DNS answer and dials only the approved numeric addresses.
func NewForwardHTTPClient() *http.Client {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	return newForwardHTTPClient(net.DefaultResolver.LookupIPAddr, dialer.DialContext)
}

func newForwardHTTPClient(lookup forwardLookup, dial forwardDial) *http.Client {
	transport := &http.Transport{
		Proxy:                  nil,
		DisableKeepAlives:      true,
		TLSHandshakeTimeout:    5 * time.Second,
		ResponseHeaderTimeout:  10 * time.Second,
		MaxResponseHeaderBytes: 64 << 10,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			resolveCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			ips, err := resolveForwardIPs(resolveCtx, host, lookup)
			cancel()
			if err != nil {
				return nil, err
			}
			var lastErr error
			for _, ip := range ips {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				conn, err := dial(ctx, network, net.JoinHostPort(ip.String(), port))
				if err == nil {
					return conn, nil
				}
				lastErr = err
			}
			if lastErr == nil {
				lastErr = errors.New("no approved forward address")
			}
			return nil, lastErr
		},
	}
	return &http.Client{
		Transport: transport,
		Timeout:   10 * time.Second,
		// No redirects, including same-origin redirects: do not resend payloads
		// or signature headers to any URL other than the configured endpoint.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}
