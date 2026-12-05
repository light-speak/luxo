// Package serve configures standalone benchmark servers, not Luxo production defaults.
package serve

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

type Config struct {
	DSN    string
	Listen string
	Pool   int
}

func Parse(args []string) (Config, error) {
	var c Config
	flags := flag.NewFlagSet("database-benchmark", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&c.DSN, "dsn", "", "explicit dedicated benchmark database")
	flags.StringVar(&c.Listen, "listen", "127.0.0.1:0", "HTTP listen address")
	flags.IntVar(&c.Pool, "pool", 16, "maximum database connections")
	if err := flags.Parse(args); err != nil {
		return c, err
	}
	if c.DSN == "" || c.Listen == "" || c.Pool < 1 || c.Pool > 1024 || flags.NArg() != 0 {
		return c, errors.New("require explicit -dsn, nonempty -listen, and -pool between 1 and 1024; no positional arguments")
	}
	return c, nil
}

// Run enables standard HTTP/1.1 and prior-knowledge h2c equally for all fixtures.
func Run(c Config, handler http.Handler) error {
	listener, err := net.Listen("tcp", c.Listen)
	if err != nil {
		return err
	}
	defer listener.Close()
	server := NewServer(handler)
	fmt.Printf("LISTEN %s\n", listener.Addr())
	return server.Serve(listener)
}

// NewServer shares transport settings, not business handlers or encoders.
func NewServer(handler http.Handler) *http.Server {
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	return &http.Server{Handler: handler, Protocols: protocols, ReadHeaderTimeout: 10 * time.Second}
}
