package h2transport

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"runtime/pprof"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

func TestRepeatedTimedOutShutdownLeavesNoWaiters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, err := NewServer(http.NotFoundHandler())
		if err != nil {
			t.Fatal(err)
		}
		conn := &faultConn{}
		ctx, cancel, err := s.admitConnection(t.Context(), conn)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			// Delay retirement until after observing shutdown's waiters.
			if err := s.runConnection(ctx, cancel, conn); !errors.Is(err, net.ErrClosed) {
				t.Errorf("forced shutdown did not close the server: %v", err)
			}
		}()
		const label = "h2-repeated-shutdown"
		pprof.Do(t.Context(), pprof.Labels(label, "waiter"), func(parent context.Context) {
			for range 8 {
				deadline, stop := context.WithCancel(parent)
				stop()
				if err := s.Shutdown(deadline); !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			}
		})
		synctest.Wait()
		var profile strings.Builder
		if err := pprof.Lookup("goroutine").WriteTo(&profile, 1); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(profile.String(), label) {
			t.Fatal("timed-out shutdown calls left waiting goroutines")
		}
	})
}

func TestShutdownWaitsForLastConnectionAfterClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, err := NewServer(http.NotFoundHandler())
		if err != nil {
			t.Fatal(err)
		}
		connections := [2]*faultConn{{}, {}}
		for _, conn := range connections {
			if _, _, err := s.admitConnection(t.Context(), conn); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		results := make(chan error, 2)
		for range cap(results) {
			go func() { results <- s.Shutdown(ctx) }()
		}
		synctest.Wait()
		s.retireConnection(connections[0])
		synctest.Wait()
		if len(results) != 0 {
			t.Error("shutdown returned before the second connection retired")
		}
		s.retireConnection(connections[1])
		for range cap(results) {
			if err := <-results; err != nil {
				t.Fatal(err)
			}
		}
	})
}

func TestShutdownDeadlineForcesConnectionCancellation(t *testing.T) {
	server, peer := net.Pipe()
	defer peer.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s, _ := NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	c := newCandidateConnection(ctx, server, s.handler)
	s.connections[server] = &serverConnection{cancel: cancel, active: c}
	defer s.retireConnection(server)
	deadline, stop := context.WithCancel(context.Background())
	stop()
	if err := s.Shutdown(deadline); !errors.Is(err, context.Canceled) || ctx.Err() == nil {
		t.Fatal("shutdown failed to cancel blocked connection", err)
	}
	if _, err := peer.Write([]byte("x")); err == nil {
		t.Fatal("socket remained open")
	}
}

func TestDrainCommandAndRepeatedShutdown(t *testing.T) {
	server, peer := net.Pipe()
	defer server.Close()
	defer peer.Close()
	c := newCandidateConnection(context.Background(), server, http.NotFoundHandler())
	c.receiver.lastStream = 7
	c.openingComplete = true
	acknowledgeTestProbe(t, c)
	if err := c.beginDrain(time.Time{}); err != nil {
		t.Fatal(err)
	}
	command, ok, err := c.inbox.poll()
	if err != nil || !ok || command.kind != drainCommand || command.streamID != 7 {
		t.Fatal(command, err)
	}
	if _, ok, err = c.inbox.poll(); ok || err != nil {
		t.Fatal("duplicate drain", err)
	}
	if err := c.receive(receiveHead(t, 9, "", true), nil); err == nil {
		t.Fatal("admitted a new stream while draining")
	}
	s, _ := NewServer(http.NotFoundHandler())
	if err := s.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := s.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestPeerGracefulGoAwayStartsDrain(t *testing.T) {
	server, peer := net.Pipe()
	defer server.Close()
	defer peer.Close()
	c := newCandidateConnection(context.Background(), server, http.NotFoundHandler())
	if err := c.dispatchFrame(&http2.GoAwayFrame{}); err != nil || !c.draining {
		t.Fatal("peer graceful close must preserve accepted streams", err)
	}
	if err := c.dispatchFrame(&http2.GoAwayFrame{ErrCode: http2.ErrCodeProtocol}); err == nil {
		t.Fatal("peer connection error ignored")
	}
}

func TestDrainRefusedUploadKeepsAcceptedResponse(t *testing.T) {
	entered, release := make(chan struct{}, 1), make(chan struct{})
	server, conn := newHandlerTestTCP(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		select {
		case <-release:
			_, _ = io.WriteString(w, "saved")
		case <-r.Context().Done():
			return
		}
	}))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(openingBytes(t)); err != nil {
		t.Fatal(err)
	}
	peer := http2.NewFramer(conn, conn)
	peer.ReadMetaHeaders = hpack.NewDecoder(4096, nil)
	headers := drainPeerHeaders(t, peer)
	headers(1, true, requestFields()...)
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	// These late frames cross the final GOAWAY, after the probe round trip.
	drained := server.beginShutdown(ctx)
	if err := peer.WritePing(true, readDrainProbe(t, peer)); err != nil {
		t.Fatal(err)
	}
	headers(3, false, requestFields()...)
	sendLateUpload(t, peer)
	if len(entered) != 0 || server.streams.used.Load() != 1 {
		t.Fatal("refused stream reached the handler or consumed capacity")
	}
	close(release)
	if head, ok := readHandlerPeerFrame(t, peer).(*http2.MetaHeadersFrame); !ok || head.StreamID != 1 || head.PseudoValue("status") != "200" {
		t.Fatal("accepted response headers missing")
	}
	if data, ok := readHandlerPeerFrame(t, peer).(*http2.DataFrame); !ok || data.StreamID != 1 || !data.StreamEnded() || string(data.Data()) != "saved" {
		t.Fatal("accepted response body missing")
	}
	select {
	case <-drained:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if server.streams.used.Load() != 0 || server.budget.used.Load() != 0 {
		t.Fatal("shutdown retained transport capacity")
	}
}

func drainPeerHeaders(t *testing.T, peer *http2.Framer) func(uint32, bool, ...hpack.HeaderField) {
	var block bytes.Buffer
	encoder := hpack.NewEncoder(&block)
	return func(id uint32, end bool, fields ...hpack.HeaderField) {
		t.Helper()
		block.Reset()
		for _, field := range fields {
			if err := encoder.WriteField(field); err != nil {
				t.Fatal(err)
			}
		}
		if err := peer.WriteHeaders(http2.HeadersFrameParam{StreamID: id, BlockFragment: block.Bytes(), EndHeaders: true, EndStream: end}); err != nil {
			t.Fatal(err)
		}
	}
}

func sendLateUpload(t *testing.T, peer *http2.Framer) {
	t.Helper()
	if err := peer.WriteData(3, true, []byte("late")); err != nil {
		t.Fatal(err)
	}
	if err := peer.WriteWindowUpdate(3, 1); err != nil {
		t.Fatal(err)
	}
	if err := peer.WriteRSTStream(3, http2.ErrCodeCancel); err != nil {
		t.Fatal(err)
	}
	if err := peer.WritePing(false, [8]byte{42}); err != nil {
		t.Fatal(err)
	}
	if goAway, ok := readHandlerPeerFrame(t, peer).(*http2.GoAwayFrame); !ok || goAway.LastStreamID != 1 || goAway.ErrCode != http2.ErrCodeNo {
		t.Fatal("GOAWAY did not stop at the accepted request")
	}
	if reset, ok := readHandlerPeerFrame(t, peer).(*http2.RSTStreamFrame); !ok || reset.StreamID != 3 || reset.ErrCode != http2.ErrCodeRefusedStream {
		t.Fatal("late request did not receive REFUSED_STREAM")
	}
	if pong, ok := readHandlerPeerFrame(t, peer).(*http2.PingFrame); !ok || !pong.IsAck() || pong.Data[0] != 42 {
		t.Fatal("connection did not survive the late frames")
	}
}

func TestDrainRefusedStreamAccounting(t *testing.T) {
	c := newCandidateConnection(t.Context(), nil, http.NotFoundHandler())
	c.openingComplete = true
	c.receiver.lastStream = 1
	acknowledgeTestProbe(t, c)
	for _, id := range []uint32{3, 5} {
		var refused http2.StreamError
		if err := c.receive(receiveHead(t, id, "", false), nil); !errors.As(err, &refused) || refused.StreamID != id || refused.Code != http2.ErrCodeRefusedStream {
			t.Fatal("expected REFUSED_STREAM", id, err)
		}
	}
	if err := c.receive(receiveHead(t, 6, "", false), nil); !errors.Is(err, http2.ConnectionError(http2.ErrCodeProtocol)) {
		t.Fatal("accepted an even client stream", err)
	}
	for _, id := range []uint32{2, 4, 7} {
		if err := c.receive(nil, receiveData(t, id, true, nil, nil)); !errors.Is(err, http2.ConnectionError(http2.ErrCodeProtocol)) {
			t.Fatal("invalid DATA stream ID", id, err)
		}
	}
	r := c.receiver
	r.window.available = 8
	padded := receiveData(t, 3, false, []byte("abc"), make([]byte, 3))
	if err := c.receive(nil, padded); err != nil || r.window.available != 1 {
		t.Fatal("discarded DATA must include padding in connection credit", r.window, err)
	}
	if err := c.receive(nil, receiveData(t, 5, true, []byte("xx"), nil)); !errors.Is(err, http2.ConnectionError(http2.ErrCodeFlowControl)) {
		t.Fatal("discarded DATA exceeded the connection window", err)
	}
	if err := c.receive(nil, receiveData(t, 5, true, []byte("x"), nil)); err != nil {
		t.Fatal(err)
	}
	if len(r.streams) != 0 || r.buffered != 0 || len(c.tasks) != 0 || r.lastStream != 1 {
		t.Fatal("rejected request advanced admission or allocated storage")
	}
	_, _, _ = c.inbox.poll() // GOAWAY
	cmd, ok, err := c.inbox.poll()
	if err != nil || !ok || cmd.kind != receiveWindowCommand || cmd.credit != (receiveCredit{connection: 8}) {
		t.Fatal("must return connection credit only", cmd, err)
	}
}

func TestDrainRefusedTrailersPreserveHPACK(t *testing.T) {
	var wire bytes.Buffer
	headers := drainPeerHeaders(t, http2.NewFramer(&wire, nil))
	trailer := hpack.HeaderField{Name: "x-shared", Value: "from-refused-trailers"}
	headers(1, false, requestFields()...)
	headers(3, false, requestFields()...)
	headers(3, true, trailer)
	headers(1, true, trailer)
	reader := newRequestFramer(&wire)
	c := newCandidateConnection(t.Context(), nil, http.NotFoundHandler())
	c.openingComplete = true
	for i := range 4 {
		frame, err := reader.ReadFrame()
		if err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			if cmd, ok, err := c.inbox.poll(); err != nil || !ok || cmd.kind != openStreamCommand || cmd.streamID != 1 {
				t.Fatal("accepted stream not registered before the probe", cmd, err)
			}
			acknowledgeTestProbe(t, c)
		}
		err = c.dispatchFrame(frame)
		if i == 1 {
			var refused http2.StreamError
			if !errors.As(err, &refused) || refused.Code != http2.ErrCodeRefusedStream {
				t.Fatal("late headers accepted", err)
			}
		} else if err != nil {
			t.Fatal("lost stream or HPACK state", err)
		}
	}
	task := c.tasks[1]
	if len(c.tasks) != 1 || task == nil || !task.dispatched || len(task.request.trailers) != 1 || task.request.trailers[0] != trailer {
		t.Fatal("accepted request lost its indexed trailer")
	}
}

// Isolate accounting for late DATA after the stream has already been refused.
func BenchmarkReceiveRefusedData(b *testing.B) {
	c := newCandidateConnection(b.Context(), nil, http.NotFoundHandler())
	c.openingComplete = true
	acknowledgeTestProbe(b, c)
	head := &http2.MetaHeadersFrame{HeadersFrame: &http2.HeadersFrame{FrameHeader: http2.FrameHeader{StreamID: 1}}, Fields: requestFields()}
	if err := c.receive(head, nil); err == nil {
		b.Fatal("admitted a stream during shutdown")
	}
	frame := receiveData(b, 1, false, make([]byte, 4096), nil)
	b.ReportAllocs()
	for b.Loop() {
		request, credit, err := c.receiver.data(frame)
		if err != nil || request != nil || credit.stream != 0 {
			b.Fatal("failed to discard refused DATA", err)
		}
	}
}

func TestDrainErrorGoAwayKeepsAcceptedLimit(t *testing.T) {
	var wire bytes.Buffer
	q, _ := testQueue(t, 1, 32)
	w := newControlWriter(newDataWriter(q, &wire, 4096))
	for _, cmd := range []controlCommand{
		{kind: openStreamCommand, streamID: 1},
		{kind: drainCommand, streamID: 1},
		{kind: abortStreamCommand, streamID: 3, code: http2.ErrCodeRefusedStream},
	} {
		if err := w.apply(cmd); err != nil {
			t.Fatal(err)
		}
	}
	protocol := http2.ConnectionError(http2.ErrCodeProtocol)
	if err := w.finishError(protocol); !errors.Is(err, protocol) {
		t.Fatal(err)
	}
	peer := http2.NewFramer(nil, &wire)
	for _, code := range []http2.ErrCode{http2.ErrCodeNo, http2.ErrCodeProtocol} {
		if code == http2.ErrCodeProtocol {
			if _, ok := readHandlerPeerFrame(t, peer).(*http2.RSTStreamFrame); !ok {
				t.Fatal("missing refusal")
			}
		}
		frame, ok := readHandlerPeerFrame(t, peer).(*http2.GoAwayFrame)
		if !ok || frame.LastStreamID != 1 || frame.ErrCode != code {
			t.Fatal("GOAWAY advanced past the last accepted stream", frame)
		}
	}
}

func TestShutdownDrainsAcceptedResponse(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	s, _ := NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		select {
		case <-release:
		case <-r.Context().Done():
			t.Error("accepted handler canceled before graceful completion")
			return
		}
		_, _ = w.Write([]byte("completed"))
	}))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- s.Serve(ln) }()
	t.Cleanup(func() { _ = s.Close(); <-served })
	tr := &http2.Transport{AllowHTTP: true, DialTLSContext: func(ctx context.Context, _, address string, _ *tls.Config) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", address)
	}}
	t.Cleanup(tr.CloseIdleConnections)
	client := &http.Client{Transport: tr, Timeout: 3 * time.Second}
	result := make(chan string, 1)
	go func() {
		res, err := client.Post("http://"+ln.Addr().String(), "application/x-luxo", nil)
		if err != nil {
			result <- err.Error()
			return
		}
		body, err := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if err != nil {
			result <- err.Error()
			return
		}
		result <- string(body)
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("handler not entered")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	drained := make(chan error, 1)
	go func() { drained <- s.Shutdown(ctx) }()
	// Listener termination proves shutdown has started, without a timing sleep.
	select {
	case err := <-served:
		served <- err
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case err := <-drained:
		t.Fatal("returned before handler completed", err)
	default:
	}
	close(release)
	if got := <-result; got != "completed" {
		t.Fatal(got)
	}
	if err := <-drained; err != nil {
		t.Fatal(err)
	}
}

func TestShutdownCancelsUndrainableConnections(t *testing.T) {
	for _, mode := range []string{"opening", "closed-mailbox", "full-mailbox"} {
		t.Run(mode, func(t *testing.T) {
			s, err := NewServer(http.NotFoundHandler())
			if err != nil {
				t.Fatal(err)
			}
			conn := &faultConn{}
			ctx, cancel, err := s.admitConnection(t.Context(), conn)
			if err != nil {
				t.Fatal(err)
			}
			defer cancel()
			if mode != "opening" {
				c := newCandidateConnection(ctx, conn, s.handler)
				c.openingComplete = true
				c.inbox, _ = newControlMailbox(1)
				if mode == "closed-mailbox" {
					c.inbox.close()
				} else if err := c.inbox.put(controlCommand{kind: pingCommand}); err != nil {
					t.Fatal(err)
				}
				s.connections[conn].active = c
			}
			go func() {
				<-ctx.Done()
				s.retireConnection(conn)
			}()
			deadline, stop := context.WithTimeout(t.Context(), time.Second)
			defer stop()
			if err := s.Shutdown(deadline); err != nil {
				t.Fatal("shutdown did not release undrainable connection", err)
			}
			if ctx.Err() == nil || !conn.closed.Load() || len(s.connections) != 0 {
				t.Fatal("shutdown retained connection")
			}
		})
	}
}

func TestCloseBetweenAdmissionAndConnectionStart(t *testing.T) {
	s, err := NewServer(http.NotFoundHandler())
	if err != nil {
		t.Fatal(err)
	}
	conn := &faultConn{}
	ctx, cancel, err := s.admitConnection(t.Context(), conn)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.runConnection(ctx, cancel, conn); !errors.Is(err, net.ErrClosed) {
		t.Fatal("closed server started connection", err)
	}
	if len(s.connections) != 0 || !conn.closed.Load() || ctx.Err() == nil {
		t.Fatal("closed server retained admitted connection")
	}
	deadline, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	if err := s.Shutdown(deadline); err != nil {
		t.Fatal("closed server retained worker", err)
	}
}
