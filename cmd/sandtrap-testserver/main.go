// Command sandtrap-testserver serves the real sandbox API routes on in-memory
// dependencies for client contract tests in other repositories. It is not a
// controller and must not be deployed.
package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"

	"github.com/sandtrap/platform/internal/controller/controllertest"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:0", "listen address")
	flag.Parse()
	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", *addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	// Callers read this line to learn the port.
	fmt.Printf("listening on http://%s\n", listener.Addr())
	if err := http.Serve(listener, controllertest.Handler()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
