package rpc

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"time"

	"github.com/light-speak/luxo/pkg/lux/rpc/contract"
)

// ProtocolVersion identifies the complete internal RPC contract, independently
// of the product version and public SDK wire format. Peers must match exactly.
const ProtocolVersion = contract.ProtocolVersion

const handshakeTimeout = 5 * time.Second
const protocolMagic = "LRPC"

func protocolPreface() [12]byte {
	var preface [12]byte
	copy(preface[:4], protocolMagic)
	binary.BigEndian.PutUint32(preface[8:], ProtocolVersion)
	return preface
}

// A readiness probe can distinguish an attempted exchange from a deadline
// caught before sending the preface or after a successful reply.
type handshakeExchangeDeadline struct{}

func (handshakeExchangeDeadline) Error() string { return context.DeadlineExceeded.Error() }
func (handshakeExchangeDeadline) Unwrap() error { return context.DeadlineExceeded }

// handshake runs only for a newly dialed connection, never on pool hits.
// Cancellation closes the connection instead of racing a deadline reset.
func (expected *requestContract) handshake(ctx context.Context, conn net.Conn, timeout time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	deadline := time.Now().Add(timeout)
	if limit, ok := ctx.Deadline(); ok && limit.Before(deadline) {
		deadline = limit
	}
	if err := conn.SetDeadline(deadline); err != nil {
		return err
	}
	var stop func() bool
	if ctx.Done() != nil {
		stop = context.AfterFunc(ctx, func() { conn.Close() })
	}
	err := expected.exchangePreface(conn)
	if stop != nil {
		stop()
	}
	if err != nil {
		if contextErr := contextErrorAfterIO(ctx, err); contextErr != nil {
			if contextErr == context.DeadlineExceeded {
				return handshakeExchangeDeadline{}
			}
			return contextErr
		}
		return err
	}
	if contextErr := ctx.Err(); contextErr != nil {
		return contextErr
	}
	return conn.SetDeadline(time.Time{})
}

func (expected *requestContract) exchangePreface(conn net.Conn) error {
	preface := protocolPreface()
	hello := preface[:]
	if expected != nil {
		if expected.err != nil {
			return expected.err
		}
		hello = expected.hello
	}
	if err := writePreface(conn, hello); err != nil {
		return err
	}
	if _, err := io.ReadFull(conn, preface[:]); err != nil {
		return err
	}
	if err := validatePreface(preface); err != nil {
		return err
	}
	if id := binary.BigEndian.Uint32(preface[4:]); id != 0 {
		return expected.mismatch(id)
	}
	return nil
}

func (methods serviceMethods) handshake(conn net.Conn) error {
	if err := conn.SetDeadline(time.Now().Add(handshakeTimeout)); err != nil {
		return err
	}
	var preface [12]byte
	if _, err := io.ReadFull(conn, preface[:]); err != nil {
		return err
	}
	// Only recognized RPC peers receive the local version. No request is read
	// before both ends have identified the same complete protocol contract.
	if string(preface[:4]) != protocolMagic {
		return fmt.Errorf("rpc: invalid protocol preface")
	}
	versionErr := validatePreface(preface)
	var mismatch uint32
	if versionErr == nil {
		id, err := methods.compare(conn, binary.BigEndian.Uint32(preface[4:]))
		if err != nil {
			return err
		}
		mismatch = id
	}
	// The peer header has been consumed. Reuse its storage for our reply.
	preface = protocolPreface()
	binary.BigEndian.PutUint32(preface[4:], mismatch)
	if err := writePreface(conn, preface[:]); err != nil {
		return err
	}
	if versionErr != nil {
		return versionErr
	}
	if mismatch != 0 {
		return ErrContractMismatch
	}
	return conn.SetDeadline(time.Time{})
}

func validatePreface(preface [12]byte) error {
	if string(preface[:4]) != protocolMagic {
		return fmt.Errorf("rpc: invalid protocol preface")
	}
	version := binary.BigEndian.Uint32(preface[8:])
	if version != ProtocolVersion {
		return fmt.Errorf("rpc: incompatible protocol version: peer=%d local=%d", version, ProtocolVersion)
	}
	return nil
}

func writePreface(conn net.Conn, preface []byte) error {
	n, err := conn.Write(preface)
	if err == nil && n != len(preface) {
		return io.ErrShortWrite
	}
	return err
}
