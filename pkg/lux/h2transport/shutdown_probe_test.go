package h2transport

import (
	"errors"
	"io"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

func TestShutdownKeepsCrossingStreams(t *testing.T) {
	for _, finish := range []string{"probe-ack", "peer-goaway"} {
		t.Run(finish, func(t *testing.T) {
			server, peer := crossingPeer(t)
			headers := drainPeerHeaders(t, peer)
			headers(1, false, requestFields()...)
			// Establish ordering without sleeps. Neither upload has completed.
			roundTripPing(t, peer, [8]byte{1})
			drained := server.beginShutdown(t.Context())
			// The client has sent HEADERS before seeing the first GOAWAY.
			headers(3, false, requestFields()...)
			probe := readDrainProbe(t, peer)
			wrong := probe
			wrong[7] ^= 1
			if err := peer.WritePing(true, wrong); err != nil {
				t.Fatal(err)
			}
			roundTripPing(t, peer, probe)
			for _, id := range []uint32{1, 3} {
				if err := peer.WriteData(id, false, []byte("save")); err != nil {
					t.Fatal(err)
				}
			}
			if finish == "peer-goaway" {
				if err := peer.WriteGoAway(0, http2.ErrCodeNo, nil); err != nil {
					t.Fatal(err)
				}
			} else if err := peer.WritePing(true, probe); err != nil {
				t.Fatal(err)
			}
			assertDrainBoundary(t, peer, 3)
			completeCrossingStreams(t, peer, headers, probe)
			select {
			case <-drained:
			case <-time.After(3 * time.Second):
				t.Fatal("shutdown stalled after both uploads completed")
			}
			if server.streams.used.Load() != 0 || server.budget.used.Load() != 0 {
				t.Fatal("shutdown retained transport capacity")
			}
		})
	}
}

func TestShutdownProbesEvenAnIdleConnection(t *testing.T) {
	server, peer := crossingPeer(t)
	roundTripPing(t, peer, [8]byte{3})
	drained := server.beginShutdown(t.Context())
	probe := readDrainProbe(t, peer)
	select {
	case <-drained:
		t.Fatal("retired an idle connection before checking for crossing streams")
	default:
	}
	if err := peer.WritePing(true, probe); err != nil {
		t.Fatal(err)
	}
	assertDrainBoundary(t, peer, 0)
	select {
	case <-drained:
	case <-time.After(3 * time.Second):
		t.Fatal("failed to retire an idle connection after the probe")
	}
}

func beginTestProbe(t testing.TB, c *candidateConnection) controlCommand {
	t.Helper()
	for range 2 {
		if err := c.beginDrain(time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
	command, ok, err := c.inbox.poll()
	if err != nil || !ok || command.kind != probeCommand {
		t.Fatal("missing drain probe", command, err)
	}
	return command
}

func acknowledgeTestProbe(t testing.TB, c *candidateConnection) {
	t.Helper()
	cmd := beginTestProbe(t, c)
	ack := &http2.PingFrame{FrameHeader: http2.FrameHeader{Flags: http2.FlagPingAck}, Data: cmd.ping}
	if err := c.dispatchFrame(ack); err != nil {
		t.Fatal(err)
	}
}

func TestShutdownProbeTimeout(t *testing.T) {
	for _, tc := range []struct {
		name            string
		remaining, want time.Duration
	}{
		{"no deadline", 0, time.Second},
		{"short deadline", 80 * time.Millisecond, 40 * time.Millisecond},
		{"long deadline", time.Minute, time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := newCandidateConnection(t.Context(), &faultConn{}, http.NotFoundHandler())
				c.openingComplete = true
				var deadline time.Time
				if tc.remaining != 0 {
					deadline = time.Now().Add(tc.remaining)
				}
				if err := c.beginDrain(deadline); err != nil {
					t.Fatal(err)
				}
				if cmd, ok, err := c.inbox.poll(); !ok || cmd.kind != probeCommand || err != nil {
					t.Fatal(cmd, ok, err)
				}
				time.Sleep(tc.want - time.Nanosecond)
				if cmd, ok, err := c.inbox.poll(); ok || err != nil {
					t.Fatal("probe finished prematurely", cmd, err)
				}
				if err := c.receive(receiveHead(t, 1, "", false), nil); err != nil {
					t.Fatal(err)
				}
				_, _, _ = c.inbox.poll() // Open the crossing stream.
				time.Sleep(time.Nanosecond)
				synctest.Wait()
				if cmd, ok, err := c.inbox.poll(); !ok || cmd.kind != drainCommand || cmd.streamID != 1 || err != nil {
					t.Fatal("timeout did not freeze the current admission boundary", cmd, ok, err)
				}
			})
		})
	}
}

func TestShutdownProbeTimeoutClosesUnavailableWriter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		conn := &faultConn{}
		c := newCandidateConnection(t.Context(), conn, http.NotFoundHandler())
		c.openingComplete = true
		beginTestProbe(t, c)
		c.inbox.close()
		time.Sleep(time.Second)
		synctest.Wait()
		if !conn.closed.Load() {
			t.Fatal("left the reader blocked after the final GOAWAY failed")
		}
	})
}

func TestShutdownProbeWriterFailure(t *testing.T) {
	for _, fail := range []int{1, 2} {
		conn := &faultConn{failWrite: fail}
		q, _ := testQueue(t, 1, 32)
		w := newControlWriter(newDataWriter(q, conn, 16))
		if err := w.apply(controlCommand{kind: probeCommand}); !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("write %d: %v", fail, err)
		}
	}
}

func TestProtocolErrorCannotDeclareQueuedRequestsUnprocessed(t *testing.T) {
	for _, probing := range []bool{false, true} {
		conn := &faultConn{}
		c := newCandidateConnection(t.Context(), conn, http.NotFoundHandler())
		c.openingComplete = true
		if probing {
			if err := c.writer.apply(beginTestProbe(t, c)); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = c.finishDrain(nil) })
		}
		// The reader can dispatch a write while the writer is still processing
		// an earlier invalid WINDOW_UPDATE. The handler may already have committed.
		if err := c.inbox.put(controlCommand{kind: windowCommand, streamID: 2, value: 1}); err != nil {
			t.Fatal(err)
		}
		if err := c.receive(receiveHead(t, 3, "", true), nil); err != nil || len(c.jobs) != 1 {
			t.Fatal("request not dispatched", err)
		}
		_, err := c.writer.writeReady(c.inbox)
		if !errors.Is(c.writer.finishError(err), http2.ConnectionError(http2.ErrCodeProtocol)) {
			t.Fatal("expected writer protocol error", err)
		}
		peer := http2.NewFramer(nil, &conn.Buffer)
		if probing {
			readDrainProbe(t, peer)
		}
		frame := readHandlerPeerFrame(t, peer)
		if end, ok := frame.(*http2.GoAwayFrame); !ok || end.ErrCode != http2.ErrCodeProtocol || end.LastStreamID < 3 {
			t.Fatalf("GOAWAY implies a potentially committed write is safe to retry: %+v", frame)
		}
	}
}

// Isolate a local shutdown from a peer-initiated drain on a warm connection.
// The sink counts flushes; the network round trip is intentionally excluded.
func BenchmarkShutdownProbe(b *testing.B) {
	for _, source := range []string{"peer", "server"} {
		b.Run(source, func(b *testing.B) {
			conn := &faultConn{}
			c := newCandidateConnection(b.Context(), conn, http.NotFoundHandler())
			c.openingComplete = true
			c.receiver.lastStream = 3
			b.ReportAllocs()
			for b.Loop() {
				conn.Reset()
				c.draining, c.writer.draining = false, false
				c.writer.drainLimit = 1<<31 - 1
				var ack *[8]byte
				if source == "server" {
					if err := c.beginDrain(time.Time{}); err != nil {
						b.Fatal(err)
					}
					if wrote, err := c.writer.writeReady(c.inbox); err != nil || !wrote {
						b.Fatal("missing probe", err)
					}
					ack = &c.drainPing
				}
				if err := c.finishDrain(ack); err != nil {
					b.Fatal(err)
				}
				if wrote, err := c.writer.writeReady(c.inbox); err != nil || !wrote || c.writer.drainLimit != 3 {
					b.Fatal("missing final GOAWAY", err)
				}
			}
			b.ReportMetric(float64(conn.writes)/float64(b.N), "writes/op")
		})
	}
}

func crossingPeer(t *testing.T) (*Server, *http2.Framer) {
	t.Helper()
	server, conn := newHandlerTestTCP(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != "saved" || r.Trailer.Get("X-Final") != "yes" {
			t.Errorf("incomplete crossing upload: %q %v %v", body, r.Trailer, err)
		}
		_, _ = w.Write(body)
	}))
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(openingBytes(t)); err != nil {
		t.Fatal(err)
	}
	peer := http2.NewFramer(conn, conn)
	peer.ReadMetaHeaders = hpack.NewDecoder(4096, nil)
	return server, peer
}

func roundTripPing(t *testing.T, peer *http2.Framer, payload [8]byte) {
	t.Helper()
	if err := peer.WritePing(false, payload); err != nil {
		t.Fatal(err)
	}
	frame := readHandlerPeerFrame(t, peer)
	if pong, ok := frame.(*http2.PingFrame); !ok || !pong.IsAck() || pong.Data != payload {
		t.Fatalf("expected PING ACK, got %v", frame)
	}
}

func readDrainProbe(t *testing.T, peer *http2.Framer) [8]byte {
	t.Helper()
	assertDrainBoundary(t, peer, 1<<31-1)
	frame := readHandlerPeerFrame(t, peer)
	probe, ok := frame.(*http2.PingFrame)
	if !ok || probe.IsAck() {
		t.Fatalf("expected shutdown PING, got %v", frame)
	}
	return probe.Data
}

func assertDrainBoundary(t *testing.T, peer *http2.Framer, id uint32) {
	t.Helper()
	frame := readHandlerPeerFrame(t, peer)
	if goAway, ok := frame.(*http2.GoAwayFrame); !ok || goAway.LastStreamID != id || goAway.ErrCode != http2.ErrCodeNo {
		t.Fatalf("expected NO_ERROR GOAWAY at %d, got %v", id, frame)
	}
}

func completeCrossingStreams(t *testing.T, peer *http2.Framer, headers func(uint32, bool, ...hpack.HeaderField), probe [8]byte) {
	t.Helper()
	// Repeated ACK/GOAWAY must neither duplicate the final frame nor retire
	// active uploads. Both streams still share their HPACK context.
	if err := peer.WritePing(true, probe); err != nil {
		t.Fatal(err)
	}
	if err := peer.WriteGoAway(0, http2.ErrCodeNo, nil); err != nil {
		t.Fatal(err)
	}
	for _, id := range []uint32{3, 1} {
		if err := peer.WriteData(id, false, []byte("d")); err != nil {
			t.Fatal(err)
		}
		headers(id, true, hpack.HeaderField{Name: "x-final", Value: "yes"})
		if head, ok := readHandlerPeerFrame(t, peer).(*http2.MetaHeadersFrame); !ok || head.StreamID != id || head.PseudoValue("status") != "200" {
			t.Fatalf("missing response headers for %d", id)
		}
		if data, ok := readHandlerPeerFrame(t, peer).(*http2.DataFrame); !ok || data.StreamID != id || !data.StreamEnded() || string(data.Data()) != "saved" {
			t.Fatalf("missing response body for %d", id)
		}
	}
}
