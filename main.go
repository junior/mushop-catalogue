// Mushop-catalogue has the products of the MuShop demo shop, in a PostgreSQL
// database, and shows them to the shop.
//
// README.md has the settings.
package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/junior/mushop-catalogue/internal/catalogue"
	"github.com/junior/mushop-catalogue/internal/web"
)

// version is set when a release is built.
var version = "dev"

func main() {
	slog.SetDefault(slog.New(web.Log{Handler: slog.NewJSONHandler(os.Stdout, nil)}))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	context.AfterFunc(ctx, stop) // a second signal ends the program at once
	if err := run(ctx, os.Getenv); err != nil {
		fmt.Fprintln(os.Stderr, "mushop-catalogue:", err)
		os.Exit(1)
	}
}

// run answers the shop until ctx ends.
func run(ctx context.Context, env func(string) string) error {
	address := env("MUSHOP_DATABASE")
	if address == "" {
		return errors.New("MUSHOP_DATABASE is not set. It has to be the address of a PostgreSQL database, like postgres://user@host:5432/name")
	}
	products, err := catalogue.Open(address)
	if err != nil {
		return fmt.Errorf("MUSHOP_DATABASE %w", err)
	}
	defer products.Close()
	listen := func(name, address string) (net.Listener, error) {
		l, err := net.Listen("tcp", cmp.Or(env(name), address))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		return l, nil
	}
	frontListener, err := listen("MUSHOP_LISTEN", "localhost:8080") // the image opens both ports for everybody
	if err != nil {
		return err
	}
	opsListener, err := listen("MUSHOP_OPS_LISTEN", "localhost:8081")
	if err != nil {
		return err
	}
	slog.Info("open", "version", version, "address", frontListener.Addr().String(), "health", opsListener.Addr().String())

	var ready atomic.Bool
	go products.KeepReady(ctx, func(count int64, err error) {
		if err != nil {
			slog.Warn("waiting for the database", "error", err)
			return
		}
		ready.Store(true)
		slog.Info("ready", "products", count)
	})

	metrics := web.NewMetrics(products.Connections)
	front, ops := newServer(web.New(products, metrics)), newServer(opsHandler(metrics, &ready))
	failed := make(chan error, 2)
	go func() { failed <- front.Serve(frontListener) }()
	go func() { failed <- ops.Serve(opsListener) }()
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	slog.Info("closing")
	end, cancel := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
	defer cancel()
	if front.Shutdown(end) != nil {
		slog.Warn("closed, although somebody still waited for an answer")
	}
	return ops.Close()
}

func newServer(h http.Handler) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    32 << 10,
		ErrorLog:          slog.NewLogLogger(slog.Default().Handler(), slog.LevelDebug),
	}
}

// opsHandler is for whoever runs the catalogue. It does not ask the database: if
// that is away, a restart of this program does not help.
func opsHandler(metrics *web.Metrics, ready *atomic.Bool) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "ok") })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !ready.Load() {
			http.Error(w, "waiting for the database", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ok")
	})
	mux.Handle("GET /metrics", metrics)
	return mux
}
