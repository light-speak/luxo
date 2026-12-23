package rpc

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/schema"
)

func TestContractTCPNeverReplaysAfterLostReply(t *testing.T) {
	t.Run("FIN", func(t *testing.T) { checkContractLostReply(t, false) })
	t.Run("RST", func(t *testing.T) { checkContractLostReply(t, true) })
}

const contractDisconnectCredit = "svc:applyCredit"

func checkContractLostReply(t *testing.T, reset bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	listener, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })

	var credits atomic.Int32
	committed := make(chan struct{})
	allowReply := make(chan struct{})
	releaseReply := sync.OnceFunc(func() { close(allowReply) })
	defer releaseReply()
	original := branchSchema(t, contractDisconnectCredit, false)
	first := contractDisconnectServer(t, original, contractDisconnectCredit, func(ctx context.Context, req *api.Request) error {
		balance := credits.Add(1)
		if balance == 2 {
			close(committed)
			select {
			case <-allowReply:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		req.Buf.B = codec.AppendSvarint(req.Buf.B, int64(balance))
		return nil
	})
	firstListener, stopFirst := serveContractDisconnect(t, first, listener)
	expected := branchSchema(t, contractDisconnectCredit, false)
	client := NewNamedClient("shop", listener.Addr().String(), expected)
	t.Cleanup(client.Close)
	id := expected.APIs[contractDisconnectCredit].ID
	call := func() ([]byte, error) { return client.CallWithMaskContext(ctx, "", id, nil, []byte{0}) }
	if body, err := call(); err != nil || !bytes.Equal(body, []byte{2}) {
		t.Fatalf("warm signed call: body=%x error=%v", body, err)
	}
	idle := cacheReadinessTestConnections(t, client, ctx, 1)[0]
	peer := shutdownTCPReader(t, first, idle).conn.(*net.TCPConn)
	dropCommittedReply(t, ctx, call, peer, committed, releaseReply, reset)
	if n, accepted := credits.Load(), firstListener.accepted.Load(); n != 2 || accepted != 1 {
		t.Fatalf("lost write was retried: credits=%d accepted sockets=%d", n, accepted)
	}
	checkContractDisconnectPool(t, client)
	stopFirst()
	if err := listener.SetDeadline(time.Time{}); err != nil {
		t.Fatal(err)
	}
	checkContractReconnect(t, ctx, listener, client, call)
	if got := credits.Load(); got != 2 {
		t.Fatalf("original write was replayed: credits=%d", got)
	}
}

func dropCommittedReply(t *testing.T, ctx context.Context, call func() ([]byte, error), peer *net.TCPConn, committed <-chan struct{}, releaseReply func(), reset bool) {
	t.Helper()
	if reset {
		if err := peer.SetLinger(0); err != nil {
			t.Fatal(err)
		}
	}

	type callResult struct {
		body []byte
		err  error
	}
	result := make(chan callResult, 1)
	go func() {
		body, err := call()
		result <- callResult{body: body, err: err}
	}()
	select {
	case <-committed:
	case reply := <-result:
		t.Fatalf("call ended before the write committed: body=%x error=%v", reply.body, reply.err)
	case <-ctx.Done():
		t.Fatal("write did not commit", ctx.Err())
	}
	// Drop the real TCP connection while the committed request is still waiting
	// to write its reply. The original service remains available for a replay.
	if err := peer.Close(); err != nil {
		t.Fatal(err)
	}
	releaseReply()
	select {
	case reply := <-result:
		readErr, ok := errors.AsType[*net.OpError](reply.err)
		failedRead := errors.Is(reply.err, io.EOF) || ok && readErr.Op == "read" && !readErr.Timeout()
		if len(reply.body) != 0 || !failedRead {
			t.Fatalf("lost reply: body=%x error=%v", reply.body, reply.err)
		}
	case <-ctx.Done():
		t.Fatal("lost reply did not return", ctx.Err())
	}
}

func checkContractReconnect(t *testing.T, ctx context.Context, listener *net.TCPListener, client *Client, call func() ([]byte, error)) {
	t.Helper()
	const debit = "svc:applyDebit"
	var debits atomic.Int32
	replacement := branchSchema(t, debit, false)
	second := contractDisconnectServer(t, replacement, debit, func(_ context.Context, req *api.Request) error {
		req.Buf.B = codec.AppendSvarint(req.Buf.B, int64(debits.Add(1)))
		return nil
	})
	secondListener, _ := serveContractDisconnect(t, second, listener)
	body, err := call()
	if len(body) != 0 || !errors.Is(err, ErrContractMismatch) || !strings.Contains(err.Error(), contractDisconnectCredit) {
		t.Fatalf("explicit reconnect: body=%x error=%v", body, err)
	}
	if accepted, n := secondListener.accepted.Load(), debits.Load(); accepted != 1 || n != 0 {
		t.Fatalf("replacement dispatch before contract verification: accepted sockets=%d debits=%d", accepted, n)
	}
	checkContractDisconnectPool(t, client)
	expected := branchSchema(t, debit, false)
	legitimate := NewNamedClient("shop", listener.Addr().String(), expected)
	t.Cleanup(legitimate.Close)
	if body, err := legitimate.CallWithMaskContext(ctx, "", expected.APIs[debit].ID, nil, []byte{0}); err != nil || !bytes.Equal(body, []byte{2}) || debits.Load() != 1 || secondListener.accepted.Load() != 2 {
		t.Fatalf("matching replacement call: body=%x error=%v debits=%d", body, err, debits.Load())
	}
}

func checkContractDisconnectPool(t *testing.T, client *Client) {
	t.Helper()
	if open, idle := client.pool.open.Load(), len(client.pool.conns); open != 0 || idle != 0 {
		t.Fatalf("failed call left a pooled socket: open=%d idle=%d", open, idle)
	}
}

func contractDisconnectServer(t *testing.T, source *schema.Schema, name string, handler api.HandlerFunc) *Server {
	t.Helper()
	router := api.NewRouter()
	router.Schema = source
	if err := router.Registry.RegisterSchemaAPIs(source); err != nil {
		t.Fatal(err)
	}
	router.HandleInternal(name, handler)
	return NewServer(router)
}

// Keep the same TCP address while swapping servers without a rebind race.
// Closing a serving view interrupts Accept and leaves the test's socket open.
type contractDisconnectListener struct{ *net.TCPListener }

func (l contractDisconnectListener) Close() error { return l.SetDeadline(time.Now()) }

func serveContractDisconnect(t *testing.T, server *Server, listener *net.TCPListener) (*rpcResponseListener, func()) {
	t.Helper()
	view := &rpcResponseListener{Listener: contractDisconnectListener{listener}}
	done := make(chan error, 1)
	go func() { done <- server.Serve(view) }()
	stop := sync.OnceFunc(func() {
		server.Close()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("RPC server did not release the listener")
		}
	})
	t.Cleanup(stop)
	return view, stop
}
