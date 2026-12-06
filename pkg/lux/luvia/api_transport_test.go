package luvia

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/schema"
	"nhooyr.io/websocket"
)

func TestGatewayAPITransportPolicy(t *testing.T) {
	for _, sample := range []struct {
		name, policy, appEnv string
		want                 int
	}{
		{"existing-production", "", "production", http.StatusOK},
		{"explicit-both", "both", "production", http.StatusOK},
		{"auto-development", "auto", "development", http.StatusOK},
		{"auto-production", "auto", "production", http.StatusUnsupportedMediaType},
		{"explicit-binary", "binary-only", "development", http.StatusUnsupportedMediaType},
		{"invalid-policy", "binary", "production", 0},
		{"invalid-auto-environment", "auto", "prod", 0},
	} {
		t.Run(sample.name, func(t *testing.T) {
			t.Setenv("LUXO_API_TRANSPORT", sample.policy)
			t.Setenv("APP_ENV", sample.appEnv)
			gateway, calls := testAPITransportGateway(t)
			mux, _, err := gateway.buildMux("test", nil)
			if sample.want == 0 {
				if err == nil || !strings.Contains(err.Error(), "LUXO_API_TRANSPORT") {
					t.Fatalf("startup error = %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/luvia", strings.NewReader(`{"$api":"answer"}`))
			req.Header.Set("X-Luxo-Mode", "json")
			if sample.want == http.StatusUnsupportedMediaType {
				req.Body = unreadAPITransportBody{t}
			}
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != sample.want {
				t.Fatalf("status = %d, want %d: %s", rec.Code, sample.want, rec.Body)
			}
			if sample.want == http.StatusUnsupportedMediaType && !strings.Contains(rec.Body.String(), "BinaryTransportRequired") {
				t.Fatalf("missing transport error: %s", rec.Body)
			}
			if got := calls.Load(); (sample.want == http.StatusOK && got != 1) || (sample.want == http.StatusUnsupportedMediaType && got != 0) {
				t.Fatalf("handler calls = %d with status %d", got, rec.Code)
			}
		})
	}
}

type unreadAPITransportBody struct{ t *testing.T }

func (r unreadAPITransportBody) Read([]byte) (int, error) {
	r.t.Fatal("body read before transport rejection")
	return 0, nil
}

func (unreadAPITransportBody) Close() error { return nil }

func TestGatewayBinaryOnlyPreservesHTTPRoutes(t *testing.T) {
	t.Setenv("LUXO_API_TRANSPORT", "binary-only")
	t.Setenv("INTROSPECTION_KEY", "schema-test-key")
	gateway, _ := testAPITransportGateway(t)
	readiness := newReadiness(nil)
	t.Cleanup(readiness.stop)
	mux, _, err := gateway.buildMux("test", readiness)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/health", "/ready", "/luvia?$schema"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-Introspection-Key", "schema-test-key")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d: %s", path, rec.Code, rec.Body)
		}
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/luvia", strings.NewReader(`{"$api":"answer"}`)))
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("missing mode: status = %d: %s", rec.Code, rec.Body)
	}
	req := httptest.NewRequest(http.MethodPost, "/luvia", bytes.NewReader([]byte{1, 0, 0}))
	req.Header.Set("X-Luxo-Mode", "binary")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), codec.AppendSvarint(nil, 42)) {
		t.Fatalf("binary response = %d %x", rec.Code, rec.Body.Bytes())
	}
}

func TestGatewayBinaryOnlyWebSocket(t *testing.T) {
	t.Setenv("LUXO_API_TRANSPORT", "binary-only")
	gateway, calls := testAPITransportGateway(t)
	mux, _ := buildTestMux(t, gateway, "test")
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/luvia", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.CloseNow() })

	if err := conn.Write(ctx, websocket.MessageBinary, []byte{api.BinaryFrameCallRequest, 1, 1, 0, 0}); err != nil {
		t.Fatal(err)
	}
	kind, data, err := conn.Read(ctx)
	want := codec.AppendSvarint([]byte{api.BinaryFrameCallSuccess, 1}, 42)
	if err != nil || kind != websocket.MessageBinary || !bytes.Equal(data, want) {
		t.Fatalf("binary message = %v %x %v, want %x", kind, data, err, want)
	}
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"$id":2,"$api":"answer"}`)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := conn.Read(ctx); websocket.CloseStatus(err) != websocket.StatusUnsupportedData {
		t.Fatalf("JSON message was not rejected with unsupported data: %v", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("handler calls = %d, want only the Binary call", got)
	}
}

func testAPITransportGateway(t *testing.T) (*Gateway, *atomic.Int64) {
	t.Helper()
	gateway := New()
	router := gateway.Router
	if err := router.Schema.RegisterAPI(&schema.API{ID: 1, Name: "answer", ReturnType: "Int"}); err != nil {
		t.Fatal(err)
	}
	if err := router.Registry.RegisterSchemaAPIs(router.Schema); err != nil {
		t.Fatal(err)
	}
	calls := &atomic.Int64{}
	router.Handle("answer", func(_ context.Context, req *api.Request) error {
		calls.Add(1)
		req.Buf.B = codec.AppendSvarint(req.Buf.B, 42)
		return nil
	})
	if err := router.Prepare(); err != nil {
		t.Fatal(err)
	}
	return gateway, calls
}
