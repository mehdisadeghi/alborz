package contacts

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

const refusedColor = `<?xml version="1.0" encoding="utf-8"?><error xmlns="DAV:"><message xmlns="http://sabredav.org/ns">Unknown property: {http://inf-it.com/ns/ab/}addressbook-color</message></error>`

// bookServer answers a request that carries the colour with the refusal Nextcloud gives, and any other
// with the success a client expects.
func bookServer(t *testing.T, bodies *[]string, code int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		*bodies = append(*bodies, string(raw))
		if strings.Contains(string(raw), "addressbook-color") {
			w.WriteHeader(code)
			io.WriteString(w, refusedColor)
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))
}

func bookURL(t *testing.T, srv *httptest.Server) *url.URL {
	t.Helper()
	base, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return base
}

// A server that does not keep InfCloud's colour answers 400, so the book is made again without it: the
// name is what the reader asked for, the colour is theirs to set on a server that keeps it.
func TestABookIsMadeWithoutAColorTheServerRefuses(t *testing.T) {
	var bodies []string
	srv := bookServer(t, &bodies, http.StatusBadRequest)
	defer srv.Close()
	if err := makeBook(context.Background(), srv.Client(), bookURL(t, srv),
		"/addressbooks/a/friends/", "Friends", "#3366cc", nil); err != nil {
		t.Fatalf("making the book: %v", err)
	}
	if len(bodies) != 2 {
		t.Fatalf("the server saw %d requests, want the colour refused and the book made without it", len(bodies))
	}
	if strings.Contains(bodies[1], "addressbook-color") {
		t.Errorf("the second request sent the colour again: %s", bodies[1])
	}
	if !strings.Contains(bodies[1], "Friends") {
		t.Errorf("the second request did not name the book: %s", bodies[1])
	}
}

// A server that refuses the request as a whole is not retried: only the colour is dropped.
func TestABookRefusedForTheWholeRequestIsNotMadeAgain(t *testing.T) {
	var bodies []string
	srv := bookServer(t, &bodies, http.StatusForbidden)
	defer srv.Close()
	err := makeBook(context.Background(), srv.Client(), bookURL(t, srv),
		"/addressbooks/a/friends/", "Friends", "#3366cc", nil)
	if err == nil {
		t.Fatal("a refused book was made")
	}
	if len(bodies) != 1 {
		t.Fatalf("the server saw %d requests, want one", len(bodies))
	}
}

// The name is written on its own when the colour is refused on a change.
func TestABookRenamedOnAColorlessServerKeepsTheName(t *testing.T) {
	var bodies []string
	srv := bookServer(t, &bodies, http.StatusBadRequest)
	defer srv.Close()
	name, color := "Foes", "#3366cc"
	if err := changeBook(context.Background(), srv.Client(), bookURL(t, srv),
		"/addressbooks/a/friends/", &name, &color); err != nil {
		t.Fatalf("changing the book: %v", err)
	}
	if len(bodies) != 2 {
		t.Fatalf("the server saw %d requests, want the colour refused and the name written without it", len(bodies))
	}
	if strings.Contains(bodies[1], "addressbook-color") {
		t.Errorf("the second request sent the colour again: %s", bodies[1])
	}
	if !strings.Contains(bodies[1], "Foes") {
		t.Errorf("the second request did not name the book: %s", bodies[1])
	}
}
