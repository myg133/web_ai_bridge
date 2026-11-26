package core

import "testing"

func TestNormalizeOrigin(t *testing.T) {
	cases := []struct{ in, want string }{
		{"https://acme.com", "acme.com"},
		{"https://acme.com/", "acme.com"},
		{"https://acme.com/orders/1024", "acme.com"},
		{"acme.com", "acme.com"},
		{"https://ACME.com", "acme.com"},
		{"https://acme.com:8443", "acme.com:8443"},
		{"http://localhost:3000", "localhost:3000"},
		{"", ""},
		{"://bad", ""},
	}
	for _, c := range cases {
		if got := NormalizeOrigin(c.in); got != c.want {
			t.Errorf("NormalizeOrigin(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
