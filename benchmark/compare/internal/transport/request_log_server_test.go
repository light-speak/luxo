package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"testing"
	"time"
)

func TestRequestLogServerReport(t *testing.T) {
	for _, kind := range []string{"luxo", "luxo-h2-prototype"} {
		for _, mode := range []string{"off", "sync", "async", "sampled"} {
			t.Run(kind+"/"+mode, func(t *testing.T) {
				var output bytes.Buffer
				s, err := NewRequestLogServer(kind, mode, &output)
				if err != nil {
					t.Fatal(err)
				}
				l, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				done := make(chan error, 1)
				go func() { done <- s.Serve(l) }()
				t.Cleanup(func() { _ = s.Close(); <-done })
				c, err := NewClient("luxo-static-h2single", l.Addr().String())
				if err != nil {
					t.Fatal(err)
				}
				defer c.Close()
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				for range 300 {
					callLoggedEcho(t, ctx, c)
				}
				c.Close()
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
				var report RequestLogReport
				if err := json.Unmarshal(output.Bytes(), &report); err != nil {
					t.Fatal(err)
				}
				if err := report.Validate(mode, 300); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func TestRequestLogReportRejectsIncompleteAccounting(t *testing.T) {
	for _, r := range []RequestLogReport{
		{Mode: "async", Delivered: 299},
		{Mode: "async", Delivered: 300, Failures: 1},
		{Mode: "sampled", Delivered: 300},
		{Mode: "off", Delivered: 1},
	} {
		if err := r.Validate(r.Mode, 300); err == nil {
			t.Fatal("accepted inconsistent log accounting", r)
		}
	}
	for _, pair := range [][2]string{{"grpc", "async"}, {"luxo", "unknown"}} {
		if _, err := NewRequestLogServer(pair[0], pair[1], &bytes.Buffer{}); err == nil {
			t.Fatal("accepted invalid configuration")
		}
	}
}
