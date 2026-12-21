package webpush

import (
	"errors"
	"strings"
	"testing"
)

func TestCheckEndpointRefuses(t *testing.T) {
	long := "https://push.example.net/" + strings.Repeat("a", MaxEndpointBytes)
	for name, raw := range map[string]string{
		"http":               "http://push.example.net/p/abc",
		"no scheme":          "//push.example.net/p/abc",
		"relative":           "/p/abc",
		"opaque":             "https:push.example.net/p/abc",
		"port 444":           "https://push.example.net:444/p/abc",
		"port 0443":          "https://push.example.net:0443/p/abc",
		"empty port":         "https://push.example.net:/p/abc",
		"IPv4 literal":       "https://203.0.113.7/p/abc",
		"IPv6 literal":       "https://[2001:db8::1]/p/abc",
		"numeric host":       "https://2130706433/p/abc",
		"short IPv4 form":    "https://127.1/p/abc",
		"user info":          "https://user@push.example.net/p/abc",
		"user and password":  "https://user:pw@push.example.net/p/abc",
		"fragment":           "https://push.example.net/p/abc#x",
		"empty fragment":     "https://push.example.net/p/abc#",
		"too long":           long,
		"empty":              "",
		"no host":            "https:///p/abc",
		"label with _":       "https://push_1.example.net/p/abc",
		"label ends with -":  "https://push-.example.net/p/abc",
		"empty label":        "https://push..example.net/p/abc",
		"trailing dot":       "https://push.example.net./p/abc",
		"percent-coded host": "https://push%2eexample.net/p/abc",
		"bad escape":         "https://push.example.net/p/%zz",
	} {
		err := CheckEndpoint(raw)
		if err == nil {
			t.Errorf("%s: %q accepted", name, raw)
		} else if !errors.Is(err, ErrEndpoint) {
			t.Errorf("%s: the error does not wrap ErrEndpoint: %v", name, err)
		}
	}
}

func TestCheckEndpointAccepts(t *testing.T) {
	max := "https://push.example.net/"
	max += strings.Repeat("a", MaxEndpointBytes-len(max))
	for _, raw := range []string{
		"https://push.example.net/p/JzLQ3raZJfFBR0aqvOMsLrt54w4rJUsV",
		"https://push.example.net:443/p/abc",
		"HTTPS://Push.Example.NET/p/abc",
		"https://push.example.net/p/abc?q=1",
		"https://localhost/p", // a DNS name: the address rule refuses it when it connects
		"https://0x7f/p",      // the same
		max,
	} {
		if err := CheckEndpoint(raw); err != nil {
			t.Errorf("%q refused: %v", raw, err)
		}
	}
}
