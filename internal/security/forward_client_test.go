package security

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestForwardSpecialNetworks(t *testing.T) {
	for _, host := range []string{"0.0.0.1", "127.0.0.1", "10.0.0.1", "100.100.100.200", "169.254.169.254", "192.0.0.1", "192.0.2.1", "198.18.0.1", "198.51.100.1", "203.0.113.1", "240.0.0.1", "168.63.129.16", "[::ffff:127.0.0.1]", "[64:ff9b::a00:1]", "[2002:a00:1::1]", "[2001:db8::1]", "[fe80::1%25eth0]", "[3fff::1]"} {
		if err := ValidateForwardURL("http://"+host+"/hook", false); !errors.Is(err, ErrPrivateForwardURL) {
			t.Errorf("%s: %v", host, err)
		}
	}
	for _, host := range []string{"8.8.8.8", "[2606:4700::1111]", "[::ffff:8.8.8.8]"} {
		if err := ValidateForwardURL("https://"+host+"/hook", false); err != nil {
			t.Errorf("%s: %v", host, err)
		}
	}
}

func TestForwardDialPinsDNSAndRechecksNextRequest(t *testing.T) {
	var lookups, dials, requests atomic.Int32
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Host != "hooks.example" || r.Method != "POST" || r.Header.Get("X-SignalBox-Signature") != "fixture" {
			t.Errorf("unexpected request: %s %s", r.Method, r.Host)
		}
		body, _ := io.ReadAll(r.Body)
		if string(body) != "{}" {
			t.Errorf("body = %q", body)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer receiver.Close()
	client := newForwardHTTPClient(func(context.Context, string) ([]net.IPAddr, error) {
		if lookups.Add(1) == 1 {
			return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}}, nil
		}
		return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
	}, func(ctx context.Context, network, address string) (net.Conn, error) {
		dials.Add(1)
		if address != "8.8.8.8:80" {
			t.Errorf("not pinned: %s", address)
			return nil, errors.New("unexpected address")
		}
		// Test-only adapter sends the approved numeric dial to a real local receiver.
		return (&net.Dialer{}).DialContext(ctx, network, receiver.Listener.Addr().String())
	})
	for i := 0; i < 2; i++ {
		req, _ := http.NewRequest(http.MethodPost, "http://hooks.example/hook", strings.NewReader("{}"))
		req.Header.Set("X-SignalBox-Signature", "fixture")
		resp, err := client.Do(req)
		if i == 0 {
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != 200 {
				t.Fatal(resp.StatusCode)
			}
		} else if !errors.Is(err, ErrPrivateForwardURL) {
			t.Fatalf("rebinding not blocked: %v", err)
		}
	}
	if lookups.Load() != 2 || dials.Load() != 1 || requests.Load() != 1 {
		t.Fatalf("lookups=%d dials=%d requests=%d", lookups.Load(), dials.Load(), requests.Load())
	}
}

func TestForwardRejectsMixedDNSBeforeAnyDial(t *testing.T) {
	client := newForwardHTTPClient(func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}, {IP: net.ParseIP("::ffff:10.0.0.1")}}, nil
	}, func(context.Context, string, string) (net.Conn, error) {
		t.Error("dial called for mixed answers")
		return nil, errors.New("unexpected dial")
	})
	_, err := client.Get("http://hooks.example/")
	if !errors.Is(err, ErrPrivateForwardURL) {
		t.Fatalf("expected policy error: %v", err)
	}
}

func TestForwardRedirectsAndEnvironmentProxyAreNotUsed(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Location", "http://127.0.0.1/private")
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	t.Setenv("HTTP_PROXY", server.URL)
	t.Setenv("HTTPS_PROXY", server.URL)
	client := newForwardHTTPClient(func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}}, nil
	}, func(ctx context.Context, network, address string) (net.Conn, error) {
		if address != "8.8.8.8:80" {
			t.Errorf("unexpected dial: %s", address)
			return nil, errors.New("unexpected dial")
		}
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	})
	if client.Transport.(*http.Transport).Proxy != nil {
		t.Fatal("proxy configured")
	}
	resp, err := client.Post("http://hooks.example/hook", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 307 || requests.Load() != 1 {
		t.Fatalf("status=%d requests=%d", resp.StatusCode, requests.Load())
	}
}

func TestForwardTLSRetainsHostnameAndVerifiesCertificate(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "example.com" || r.TLS.ServerName != "example.com" {
			t.Errorf("host=%s SNI=%s", r.Host, r.TLS.ServerName)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	lookup := func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}}, nil
	}
	dial := func(ctx context.Context, network, address string) (net.Conn, error) {
		if address != "8.8.8.8:443" {
			return nil, errors.New("unexpected address")
		}
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}
	client := newForwardHTTPClient(lookup, dial)
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client.Transport.(*http.Transport).TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	resp, err := client.Get("https://example.com/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if _, err := client.Get("https://wrong.example/"); err == nil {
		t.Fatal("invalid certificate hostname accepted")
	}
}
