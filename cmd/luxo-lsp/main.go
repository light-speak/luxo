package main

import (
	"log"
	"os"

	"github.com/light-speak/luxo/pkg/lsp"
)

func main() {
	logger := log.New(os.Stderr, "", log.LstdFlags)
	server := lsp.NewServer(os.Stdin, os.Stdout, logger)

	if err := server.Run(); err != nil {
		logger.Printf("server error: %v", err)
		os.Exit(1)
	}
}
