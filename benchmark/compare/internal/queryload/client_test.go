package queryload

import (
	"context"
	contract "luxo-benchmark-contract"
	"net/http"
	"net/http/httptest"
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
