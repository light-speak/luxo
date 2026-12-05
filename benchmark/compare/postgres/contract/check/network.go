package check

import (
	"bytes"
	"encoding/json"
	"io"
	contract "luxo-benchmark-contract"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"luxo-benchmark-contract/serve"
)

// Network exercises a real socket. The proxy is for correctness, never timing.
func Network(t *testing.T, handler http.Handler) http.Handler {
	t.Helper()
	mode := os.Getenv("BENCH_TEST_PROTOCOL")
	if mode == "" {
		return handler
	}
	if mode != "h1" && mode != "h2" {
		t.Fatalf("unsupported test protocol %q", mode)
	}
	server := httptest.NewUnstartedServer(handler)
	server.Config = serve.NewServer(handler)
	server.Start()
	t.Cleanup(server.Close)
	protocols := new(http.Protocols)
	protocols.SetHTTP1(mode == "h1")
	protocols.SetUnencryptedHTTP2(mode == "h2")
	transport := &http.Transport{Protocols: protocols}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	var exchanges []contract.Exchange
	t.Cleanup(func() {
		path := os.Getenv("BENCH_CASE_FILE")
		if path == "" || t.Failed() {
			return
		}
		raw, err := json.MarshalIndent(exchanges, "", "  ")
		if err != nil {
			t.Error(err)
			return
		}
		if err := os.WriteFile(path, append(raw, '\n'), 0600); err != nil {
			t.Error(err)
		}
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		request, err := http.NewRequestWithContext(r.Context(), r.Method, server.URL+r.URL.RequestURI(), bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header = r.Header.Clone()
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		expected := 1
		if mode == "h2" {
			expected = 2
		}
		if response.ProtoMajor != expected {
			t.Fatalf("expected %s, got %s", mode, response.Proto)
		}
		for key, values := range response.Header {
			w.Header()[key] = values
		}
		w.WriteHeader(response.StatusCode)
		result, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(result); err != nil {
			t.Fatal(err)
		}
		name, _ := r.Context().Value(caseKey{}).(string)
		exchanges = append(exchanges, contract.Exchange{Name: name, Path: r.URL.RequestURI(), Headers: r.Header.Clone(), Request: body, Response: result, Status: response.StatusCode})
	})
}
