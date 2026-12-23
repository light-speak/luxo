package transport

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"connectrpc.com/connect"
	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/light-speak/luxo/pkg/lux/codec"
	luxorpc "github.com/light-speak/luxo/pkg/lux/rpc"
	"golang.org/x/net/http2"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/types/known/wrapperspb"
	"luxo-benchmark/internal/generated"
)

type Client struct {
	pooledRequest bool
	sizedResponse bool
	kind, address string
	http          *http.Client
	rpc           *grpc.ClientConn
	luxoRPC       *luxorpc.Client
	connect       *connect.Client[wrapperspb.BytesValue, wrapperspb.BytesValue]
}

func newRPCClient(client *luxorpc.Client, err error) (*Client, error) {
	if err != nil {
		return nil, err
	}
	return &Client{kind: "luxo-rpc", luxoRPC: client}, nil
}

func NewClient(kind, address string) (*Client, error) {
	switch kind {
	case "luxo-rpc":
		return newRPCClient(generated.NewEchoClient(address))
	case "grpc":
		conn, err := grpc.NewClient(address, grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxMessage), grpc.MaxCallSendMsgSize(maxMessage)))
		return &Client{kind: kind, rpc: conn}, err
	default:
		return newHTTPClient(kind, address)
	}
}

func newHTTPClient(kind, address string) (*Client, error) {
	if kind == "luxo-h2-prototype" {
		kind = "luxo-static-pooled-h2single-buffered-8k"
	}
	pooledRequest := kind == "luxo-static-pooled-h2single-buffered-8k"
	if pooledRequest {
		kind = "luxo-static-sized-h2single-buffered-8k"
	}
	readSize := 32 << 10
	if kind == "luxo-static-sized-h2single-buffered-8k" {
		readSize = 8 << 10
	}
	kind, buffered, _ := readBufferVariant(kind)
	sizedResponse := kind == "luxo-sized" || kind == "luxo-static-sized-h2single" || kind == "luxo-h2-engine"
	aligned := kind == "luxo-static-h2single" || kind == "luxo-static-sized-h2single" || kind == "luxo-h2-engine"
	if kind == "luxo-sized" {
		kind = "luxo"
	}
	if aligned {
		kind = "luxo-static"
	}
	single := aligned || kind == "luxo-h2single" || kind == "connect-h2single"
	if kind == "luxo-h2single" {
		kind = "luxo"
	}
	if kind == "connect-h2single" {
		kind = "connect"
	}
	c := &Client{kind: kind, address: "http://" + address, sizedResponse: sizedResponse, pooledRequest: pooledRequest}
	if kind != "luxo" && kind != "luxo-static" && kind != "rest" && kind != "connect" {
		return nil, fmt.Errorf("unknown framework %q", kind)
	}
	c.http = &http.Client{Transport: &http2.Transport{AllowHTTP: true, DisableCompression: true, DialTLSContext: func(ctx context.Context, network, addr string, _ *tls.Config) (net.Conn, error) {
		conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		if buffered {
			return bufferReadsSize(conn, readSize), nil
		}
		return conn, nil
	}}}
	if single {
		protocols := new(http.Protocols)
		protocols.SetUnencryptedHTTP2(true)
		c.http.Transport = &http.Transport{
			Protocols: protocols, DisableCompression: true,
			MaxConnsPerHost: 1, MaxIdleConnsPerHost: 1,
			DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
				conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, address)
				if err != nil {
					return nil, err
				}
				if buffered {
					return bufferReadsSize(conn, readSize), nil
				}
				return conn, nil
			},
		}
	}
	if kind == "connect" {
		c.connect = connect.NewClient[wrapperspb.BytesValue, wrapperspb.BytesValue](c.http, c.address+method)
	}
	return c, nil
}

func (c *Client) Close() {
	if c.luxoRPC != nil {
		c.luxoRPC.Close()
	}
	if c.rpc != nil {
		_ = c.rpc.Close()
	}
	if c.http != nil {
		c.http.CloseIdleConnections()
	}
}

func setRequestHeaders(header http.Header, binary bool) {
	if binary {
		header.Set("X-Luxo-Mode", "binary")
		header.Set("Content-Type", "application/octet-stream")
	} else {
		header.Set("Content-Type", "application/json")
	}
}

func (c *Client) Call(ctx context.Context, data []byte) ([]byte, error) {
	if c.luxoRPC != nil {
		params := encodeEchoParams(data)
		raw, err := c.luxoRPC.CallWithMaskContext(ctx, "", 1, nil, params)
		if err != nil {
			return nil, err
		}
		d := codec.NewDecoder(raw)
		value := d.ReadBytes()
		return value, d.Finish()
	}
	if c.rpc != nil {
		var out wrapperspb.BytesValue
		err := c.rpc.Invoke(ctx, method, &wrapperspb.BytesValue{Value: data}, &out)
		return out.Value, err
	}
	if c.connect != nil {
		out, err := c.connect.CallUnary(ctx, connect.NewRequest(&wrapperspb.BytesValue{Value: data}))
		if err != nil {
			return nil, err
		}
		return out.Msg.Value, nil
	}
	req, owner, err := c.newRequest(ctx, data)
	if err != nil {
		return nil, err
	}
	if owner != nil {
		defer owner.release()
	}
	setRequestHeaders(req.Header, c.kind == "luxo" || c.kind == "luxo-static")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("unexpected HTTP status %d", resp.StatusCode)
	}
	if resp.ProtoMajor != 2 {
		return nil, fmt.Errorf("HTTP/2 required, got %s", resp.Proto)
	}
	raw, err := c.readResponse(resp)
	if err != nil {
		return nil, err
	}
	if len(raw) > maxMessage {
		return nil, fmt.Errorf("oversized response")
	}
	if c.kind == "luxo" || c.kind == "luxo-static" {
		d := codec.NewDecoder(raw)
		value := d.ReadBytes()
		return value, d.Finish()
	}
	var value envelope
	err = json.Unmarshal(raw, &value)
	return value.Data, err
}

func (c *Client) newRequest(ctx context.Context, data []byte) (*http.Request, *requestBytes, error) {
	if c.pooledRequest && len(data) <= requestPoolLimit-16 {
		return newPooledRequest(ctx, c.address+"/luvia", data)
	}
	body, err := c.encode(data)
	if err != nil {
		return nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.address+"/luvia", bytes.NewReader(body))
	return req, nil, err
}

func (c *Client) readResponse(resp *http.Response) ([]byte, error) {
	if c.sizedResponse {
		return readSizedResponse(resp.Body, resp.ContentLength)
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxMessage+1))
}

var echoParams = []api.ParamMeta{{Name: "data", Type: "Bytes", FieldID: 1}}

func (c *Client) encode(data []byte) ([]byte, error) {
	if c.kind == "luxo-static" {
		// Typed diagnostic counterpart, not a generated Go SDK.
		buf := make([]byte, 0, len(data)+16)
		buf = codec.AppendVarint(buf, 1)
		buf = codec.AppendVarint(buf, 0)
		enc := codec.NewEncoder(buf)
		enc.WriteFieldBytes(1, data)
		enc.WriteEnd()
		return enc.Bytes(), nil
	}
	if c.kind == "luxo" {
		return api.EncodeBinaryRequest(1, nil, map[string]any{"data": data}, echoParams)
	}
	return json.Marshal(envelope{Data: data})
}

func encodeEchoParams(data []byte) []byte {
	enc := codec.NewEncoder(make([]byte, 0, len(data)+16))
	enc.WriteFieldBytes(1, data)
	enc.WriteEnd()
	return enc.Bytes()
}
