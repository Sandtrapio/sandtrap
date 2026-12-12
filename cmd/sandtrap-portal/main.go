// Command sandtrap-portal serves the Sandtrap portal: the status page and the API it calls.
//
//	PORTAL_MOCK=1       serve fixture data instead of calling the controller
//	CONTROLLER_URL      controller base URL (required unless mock)
//	PORTAL_ACTOR_ID     fixed actor sent upstream (required unless mock)
//	PORT                listen port, default 8080
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/sandtrap/platform/internal/portal"
	"github.com/sandtrap/platform/web"
)

func main() {
	cfg := portal.Config{
		ControllerURL: os.Getenv("CONTROLLER_URL"),
		ActorID:       os.Getenv("PORTAL_ACTOR_ID"),
		Mock:          os.Getenv("PORTAL_MOCK") == "1",
		UI:            web.Dist,
	}
	handler, err := portal.New(cfg)
	if err != nil {
		log.Fatal(err)
	}
	if cfg.Mock {
		log.Print("MOCK MODE: /api/status serves fake fixture data, not the live controller")
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      portal.DefaultUpstreamTimeout + 5*time.Second,
		IdleTimeout:       60 * time.Second,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	log.Printf("portal listening on %s", srv.Addr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}
