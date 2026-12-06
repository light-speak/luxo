package queryload

import (
	"context"
	contract "luxo-benchmark-contract"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestResponseVerification(t *testing.T) {
	for _, tc := range []struct {
		name, response string
		status         int
		fail           bool
	}{
		{"valid", "exact", 200, false}, {"wrong body", "wrong", 200, true}, {"wrong status", "exact", 500, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.response))
			}))
			defer server.Close()
			c, err := New(server.URL, "h1", contract.Exchange{Path: "/fair/getPost", Request: []byte("request"), Response: []byte("exact"), Status: 200}, 1)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			_, err = c.Call(context.Background(), []byte("request"))
			if (err != nil) != tc.fail {
				t.Fatalf("error=%v", err)
			}
		})
	}
}

func TestBindJSONResponseUsesByteChecksAfterPreflight(t *testing.T) {
	var calls atomic.Int32
	compact := []byte(`{"id":"9007199254740993","summary":{},"title":"x, y"}`)
	spaced := []byte(`{"id":"9007199254740993", "summary":{}, "title":"x, y"}`)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) <= 2 {
			_, _ = w.Write(spaced)
		} else {
			_, _ = w.Write(compact)
		}
	}))
	defer server.Close()
	exchange := contract.Exchange{Path: "/posts", Request: []byte("{}"), Response: compact, Status: 200}
	c, err := New(server.URL, "h1", exchange, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	got, err := c.BindJSONResponse(t.Context())
	if err != nil || string(got) != string(spaced) {
		t.Fatalf("preflight returned %s, %v", got, err)
	}
	if _, err := c.Call(t.Context(), exchange.Request); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Call(t.Context(), exchange.Request); err == nil {
		t.Fatal("accepted different bytes after preflight")
	}
	if EqualJSON(compact, []byte(`{"id":"9007199254740992","summary":{},"title":"x, y"}`)) ||
		EqualJSON([]byte("invalid"), []byte("invalid")) {
		t.Fatal("accepted changed data or invalid JSON")
	}
}

func TestInvalidConfiguration(t *testing.T) {
	exchange := contract.Exchange{Path: "/fair/getPost", Request: []byte("request"), Response: []byte("exact"), Status: 200}
	for _, address := range []string{"", "https://localhost", "http://user@localhost", "http://localhost/path", "http://localhost?x=1"} {
		if c, err := New(address, "h1", exchange, 1); err == nil {
			c.Close()
			t.Fatalf("accepted address %q", address)
		}
	}
	for _, protocol := range []string{"", "h3"} {
		if c, err := New("http://localhost", protocol, exchange, 1); err == nil {
			c.Close()
			t.Fatalf("accepted protocol %q", protocol)
		}
	}
	for _, count := range []int{0, 1025} {
		if c, err := New("http://localhost", "h1", exchange, count); err == nil {
			c.Close()
			t.Fatal("accepted worker count")
		}
	}
	exchange.Status = 404
	if c, err := New("http://localhost", "h1", exchange, 1); err == nil {
		c.Close()
		t.Fatal("accepted failed fixture")
	}
}
