// Package queryload replays verified query bodies for server/transport benchmarks.
// It does not represent any SDK or include application encode/decode costs.
package queryload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	contract "luxo-benchmark-contract"
)

const maxBody = 2 << 20

type Client struct {
	client    *http.Client
	transport *http.Transport
	address   string
	exchange  contract.Exchange
	protocol  int
}

func New(address, protocol string, exchange contract.Exchange, workers int) (*Client, error) {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "http" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, errors.New("address must be an HTTP origin without credentials, path or query")
	}
	if workers < 1 || workers > 1024 || (protocol != "h1" && protocol != "h2") {
		return nil, errors.New("invalid protocol or worker count")
	}
	if exchange.Status != 200 || len(exchange.Response) == 0 || len(exchange.Response) > maxBody || len(exchange.Request) > maxBody || !strings.HasPrefix(exchange.Path, "/") || strings.HasPrefix(exchange.Path, "//") {
		return nil, errors.New("require a successful bounded fixture exchange and relative request path")
	}
	protocols := new(http.Protocols)
	protocols.SetHTTP1(protocol == "h1")
	protocols.SetUnencryptedHTTP2(protocol == "h2")
	transport := &http.Transport{Protocols: protocols, DisableCompression: true, MaxConnsPerHost: workers, MaxIdleConnsPerHost: workers}
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	major := 1
	if protocol == "h2" {
		major = 2
	}
	return &Client{client: client, transport: transport, address: strings.TrimRight(address, "/") + exchange.Path, exchange: exchange, protocol: major}, nil
}

func (c *Client) Close() { c.transport.CloseIdleConnections() }

func (c *Client) Call(ctx context.Context, payload []byte) ([]byte, error) {
	body, err := c.readResponse(ctx, payload)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(body, c.exchange.Response) {
		return nil, errors.New("response body differs from semantically verified fixture")
	}
	// The existing load runner checks this success token; no response decoding is claimed.
	return payload, nil
}

// BindJSONResponse runs once before warmup. Protobuf's JSON whitespace can
// differ across executable builds. All subsequent requests still check bytes.
func (c *Client) BindJSONResponse(ctx context.Context) ([]byte, error) {
	body, err := c.readResponse(ctx, c.exchange.Request)
	if err != nil {
		return nil, err
	}
	if !EqualJSON(body, c.exchange.Response) {
		return nil, errors.New("JSON response differs from semantically verified fixture")
	}
	c.exchange.Response = body
	return body, nil
}

func EqualJSON(first, second []byte) bool {
	var a, b bytes.Buffer
	return json.Compact(&a, first) == nil && json.Compact(&b, second) == nil && bytes.Equal(a.Bytes(), b.Bytes())
}

func (c *Client) readResponse(ctx context.Context, payload []byte) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.address, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	request.Header = http.Header(c.exchange.Headers).Clone()
	response, err := c.client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != c.exchange.Status || response.ProtoMajor != c.protocol {
		return nil, fmt.Errorf("unexpected response: status %d, protocol %s", response.StatusCode, response.Proto)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxBody+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxBody {
		return nil, errors.New("response exceeds fixture size limit")
	}
	return body, nil
}
