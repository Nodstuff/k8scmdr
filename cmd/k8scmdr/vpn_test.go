package main

import (
	"io"
	"testing"
)

func TestEnsureResolverRefusesUnsafeDomains(t *testing.T) {
	for _, d := range []string{"dev.example.com$(id)", "dev.example.com\"; id; \"", "../../etc/sudoers", "dev..example.com"} {
		if err := ensureResolver(io.Discard, d, "10.99.0.1"); err == nil {
			t.Errorf("domain %q accepted", d)
		}
	}
	if err := ensureResolver(io.Discard, "dev.example.com", "10.99.0.1; id"); err == nil {
		t.Error("a DNS server that is not an address accepted")
	}
}
