// Command sandtrap-portal serves the Sandtrap portal: the status page and the API it calls.
//
//	PORTAL_MOCK=1       serve fixture data instead of calling the controller
//	CONTROLLER_URL      controller base URL (required unless mock)
//	PORTAL_ACTOR_ID     fixed actor sent upstream (required unless mock)
//	PORT                listen port, default 8080
//	PORTAL_SHARED_SECRET            HTTP Basic password for every path but /healthz (any username)
//	PORTAL_REQUIRE_SHARED_SECRET    anything but "" or "0": refuse to start without the secret
//
// The container image sets PORTAL_REQUIRE_SHARED_SECRET=1, so a deployed portal cannot come
// up open. A local run without either variable stays open. The secret is never logged.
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

// newHandler builds the portal from the environment and says in logger how it is set up.
// It never logs, or puts in an error, the shared secret.
func newHandler(getenv func(string) string, logger *log.Logger) (http.Handler, error) {
	require := getenv("PORTAL_REQUIRE_SHARED_SECRET")
	cfg := portal.Config{
		ControllerURL:       getenv("CONTROLLER_URL"),
		ActorID:             getenv("PORTAL_ACTOR_ID"),
		Mock:                getenv("PORTAL_MOCK") == "1",
		UI:                  web.Dist,
		SharedSecret:        getenv("PORTAL_SHARED_SECRET"),
		RequireSharedSecret: require != "" && require != "0", // fail closed: any other value counts as on
	}
	handler, err := portal.New(cfg)
	if err != nil {
		return nil, err
	}
	if cfg.Mock {
		logger.Print("MOCK MODE: /api/status serves fake fixture data, not the live controller")
	}
	if cfg.SharedSecret != "" {
		logger.Print("shared-secret gate ON: every path except /healthz needs HTTP Basic credentials")
	} else {
		logger.Print("shared-secret gate OFF: the portal is OPEN to anyone who can reach it")
	}
	return handler, nil
}

func main() {
	handler, err := newHandler(os.Getenv, log.Default())
	if err != nil {
		log.Fatal(err)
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
