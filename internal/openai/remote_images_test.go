package openai

import (
	"net"
	"testing"
)

func TestPublicImageIPRejectsInternalRanges(t *testing.T) {
	for _, raw := range []string{"127.0.0.1", "10.0.0.1", "100.64.0.1", "169.254.1.1", "192.168.1.1", "198.18.0.1", "::1", "fc00::1", "fe80::1"} {
		if publicImageIP(net.ParseIP(raw)) {
			t.Fatalf("accepted non-public address %s", raw)
		}
	}
	for _, raw := range []string{"1.1.1.1", "8.8.8.8", "2606:4700:4700::1111"} {
		if !publicImageIP(net.ParseIP(raw)) {
			t.Fatalf("rejected public address %s", raw)
		}
	}
}

func TestValidateRemoteImageURL(t *testing.T) {
	if err := validateRemoteImageURL("https://images.example/test.png"); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{"http://images.example/test.png", "https://user:pass@images.example/test.png", "https://images.example:8443/test.png", "https://images.example/test.png#fragment"} {
		if err := validateRemoteImageURL(raw); err == nil {
			t.Fatalf("accepted unsafe URL %q", raw)
		}
	}
}
