package serve

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
)

func TestServerProtocols(t *testing.T) {
	for _, major := range []int{1, 2} {
		t.Run(strconv.Itoa(major), func(t *testing.T) {
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.ProtoMajor != major {
					t.Errorf("protocol %s", r.Proto)
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			server.Config = NewServer(server.Config.Handler)
			server.Start()
			defer server.Close()
			protocols := new(http.Protocols)
			protocols.SetHTTP1(major == 1)
			protocols.SetUnencryptedHTTP2(major == 2)
			transport := &http.Transport{Protocols: protocols}
			defer transport.CloseIdleConnections()
			client := &http.Client{Transport: transport}
			response, err := client.Get(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			if response.ProtoMajor != major || response.StatusCode != http.StatusNoContent {
				t.Fatalf("response=%v", response)
			}
		})
	}
}
