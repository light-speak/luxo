package transport

import (
	"bytes"
	"context"
	"errors"
	"os"
	"testing"
)

func TestExperimentalBodyLease(t *testing.T) {
	if os.Getenv("LUXO_BODY_LEASE_DIAGNOSTIC") != "1" {
		t.Skip("experimental body lease overlay only")
	}
	req, owner, err := newPooledRequest(context.Background(), "http://localhost/", []byte{7, 9})
	if err != nil {
		t.Fatal(err)
	}
	lease, ok := req.Body.(interface {
		LockHTTP2Body() ([]byte, bool, error)
		UnlockHTTP2Body()
	})
	if !ok {
		t.Fatal("missing body lease")
	}
	body, handled, err := lease.LockHTTP2Body()
	if err != nil || !handled || !bytes.Equal(body, *owner.buf) {
		t.Fatal(handled, err)
	}
	owner.release()
	lease.UnlockHTTP2Body()
	if err := req.Body.Close(); err != nil {
		t.Fatal(err)
	}
	_, handled, err = lease.LockHTTP2Body()
	if !handled || !errors.Is(err, errRequestReleased) {
		t.Fatal(handled, err)
	}
	if err := req.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if owner.refs.Load() != 0 {
		t.Fatal("lease retained body")
	}
}
