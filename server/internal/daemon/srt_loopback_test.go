package daemon

import (
	"net"
	"net/url"
	"testing"

	"golang.org/x/net/http/httpproxy"
)

func TestProxyRoutableSRTURLRewritesOnlyHTTPHostLoopback(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "localhost", input: "http://localhost:8080", want: "http://127.1:8080"},
		{name: "IPv4", input: "http://127.0.0.1:19514/repo/checkout", want: "http://127.1:19514/repo/checkout"},
		{name: "IPv6", input: "http://[::1]:8080", want: "http://127.1:8080"},
		{name: "remote", input: "https://api.multica.ai", want: "https://api.multica.ai"},
		{name: "TLS loopback", input: "https://localhost:8443", wantErr: true},
		{name: "relative", input: "/api", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := proxyRoutableSRTURL(tt.input)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("proxyRoutableSRTURL(%q) = %q, want error", tt.input, got)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("proxyRoutableSRTURL(%q) = %q, %v; want %q", tt.input, got, err, tt.want)
			}
		})
	}
}

func TestSRTLoopbackAliasUsesProxyAndResolvesToHostLoopback(t *testing.T) {
	proxyURL, err := url.Parse("http://proxy.invalid:3128")
	if err != nil {
		t.Fatal(err)
	}
	config := httpproxy.Config{
		HTTPProxy: proxyURL.String(),
		NoProxy:   "localhost,::1",
	}
	requestURL, err := url.Parse("http://" + srtProxyLoopbackHost + ":19514/health")
	if err != nil {
		t.Fatal(err)
	}
	selected, err := config.ProxyFunc()(requestURL)
	if err != nil {
		t.Fatal(err)
	}
	if selected == nil || selected.String() != proxyURL.String() {
		t.Fatalf("proxy = %v, want %s", selected, proxyURL)
	}
	addresses, err := net.LookupHost(srtProxyLoopbackHost)
	if err != nil {
		t.Fatal(err)
	}
	if len(addresses) == 0 || addresses[0] != "127.0.0.1" {
		t.Fatalf("%s resolves to %v, want 127.0.0.1", srtProxyLoopbackHost, addresses)
	}
}
