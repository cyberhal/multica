package daemon

import (
	"errors"
	"net"
	"net/url"
	"strings"
)

// srtProxyLoopbackHost is accepted by the host resolver as 127.0.0.1 on the
// supported platforms, while HTTP proxy selection does not classify it as a
// literal loopback address. This keeps host-loopback requests on SRT's proxy
// path without widening the sandbox-local NO_PROXY allowance.
const srtProxyLoopbackHost = "127.1"

func proxyRoutableSRTURL(raw string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", err
	}
	if parsed.Scheme == "" || parsed.Host == "" {
		return "", errors.New("SRT host URL must be absolute")
	}
	hostname := parsed.Hostname()
	if !isLoopbackHostname(hostname) {
		return parsed.String(), nil
	}
	if parsed.Scheme != "http" {
		return "", errors.New("SRT cannot safely rewrite an HTTPS loopback URL without changing its TLS identity")
	}
	if port := parsed.Port(); port != "" {
		parsed.Host = net.JoinHostPort(srtProxyLoopbackHost, port)
	} else {
		parsed.Host = srtProxyLoopbackHost
	}
	return parsed.String(), nil
}

func isLoopbackHostname(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
