package alborz

import (
	"context"
	"errors"
	"testing"
)

func TestCheckServiceURLRefusesUnsafeServers(t *testing.T) {
	s := &Server{Options: &Options{}}
	cases := []struct {
		raw  string
		want error
	}{
		{"not a url", ErrServiceNotURL},
		{"http://mail.example.org/", ErrServiceNotHTTPS},
		{"https:///path", ErrServiceNotURL},
		{"https://127.0.0.1/", ErrServicePrivate},
		{"https://10.0.0.1/", ErrServicePrivate},
		{"https://169.254.169.254/", ErrServicePrivate},
		{"https://100.64.0.1/", ErrServicePrivate},
		{"https://192.0.2.1/", ErrServicePrivate},
		{"https://198.18.0.1/", ErrServicePrivate},
		{"https://[::1]/", ErrServicePrivate},
		{"https://[fe80::1]/", ErrServicePrivate},
		{"https://[fd00::1]/", ErrServicePrivate},
		{"https://[64:ff9b::a00:1]/", ErrServicePrivate},
		{"https://[2002:0a00:0001::1]/", ErrServicePrivate},
		{"https://localhost/", ErrServicePrivate},
	}
	for _, c := range cases {
		err := s.CheckServiceURL(context.Background(), c.raw)
		if !errors.Is(err, c.want) {
			t.Errorf("CheckServiceURL(%q) = %v, want %v", c.raw, err, c.want)
		}
	}
}

func TestCheckServiceURLAcceptsPublicHTTPS(t *testing.T) {
	s := &Server{Options: &Options{}}
	for _, raw := range []string{"https://93.184.216.34/", "https://[2606:2800:220:1:248:1893:25c7:264c]/"} {
		if err := s.CheckServiceURL(context.Background(), raw); err != nil {
			t.Errorf("CheckServiceURL(%q) = %v", raw, err)
		}
	}
}

func TestCheckServiceURLPrivateServicesAllowsLocalHTTP(t *testing.T) {
	s := &Server{Options: &Options{PrivateServices: true}}
	if err := s.CheckServiceURL(context.Background(), "http://127.0.0.1:8080/"); err != nil {
		t.Errorf("private services refused a local server: %v", err)
	}
}
