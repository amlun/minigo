package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"minigo/internal/infrastructure/config"
	"minigo/internal/infrastructure/id"
	"minigo/internal/infrastructure/logging"
	httpx "minigo/internal/interfaces/http"

	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
	"github.com/uptrace/bun/driver/pgdriver"
)

// connectDB bounds the pool and verifies connectivity before serving traffic.
func connectDB(ctx context.Context) (*bun.DB, error) {
	connector, err := pgdriver.NewDriver().OpenConnector(config.GetDBDsn())
	if err != nil {
		return nil, errors.New("invalid DB_DSN")
	}
	connector.(*pgdriver.Connector).Config().DialTimeout = config.GetDuration("DB_CONNECT_TIMEOUT")
	sqldb := sql.OpenDB(connector)
	sqldb.SetMaxOpenConns(config.GetDBMaxOpenConns())
	sqldb.SetMaxIdleConns(config.GetDBMaxIdleConns())
	sqldb.SetConnMaxLifetime(config.GetDuration("DB_CONN_MAX_LIFETIME"))
	sqldb.SetConnMaxIdleTime(config.GetDuration("DB_CONN_MAX_IDLE_TIME"))
	db := bun.NewDB(sqldb, pgdialect.New())
	pingCtx, cancel := context.WithTimeout(ctx, config.GetDuration("DB_CONNECT_TIMEOUT"))
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		_ = db.Close()
		// Driver errors can contain the DSN; keep credentials out of startup logs.
		return nil, errors.New("database connection failed; check DB_DSN and PostgreSQL availability")
	}
	return db, nil
}

func newHTTPServer(handler http.Handler) *http.Server {
	return &http.Server{
		Addr: ":" + config.GetPort(), Handler: handler,
		ReadHeaderTimeout: config.GetDuration("HTTP_READ_HEADER_TIMEOUT"),
		ReadTimeout:       config.GetDuration("HTTP_READ_TIMEOUT"),
		WriteTimeout:      config.GetDuration("HTTP_WRITE_TIMEOUT"),
		IdleTimeout:       config.GetDuration("HTTP_IDLE_TIMEOUT"),
	}
}

func serve(ctx context.Context, server *http.Server) error {
	listener, err := net.Listen("tcp", server.Addr)
	if err != nil {
		return err
	}
	return serveOnListener(ctx, server, listener)
}

func serveOnListener(ctx context.Context, server *http.Server, listener net.Listener) error {
	result := make(chan error, 1)
	go func() { result <- server.Serve(listener) }()
	select {
	case err := <-result:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), config.GetDuration("HTTP_SHUTDOWN_TIMEOUT"))
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			_ = server.Close()
			return fmt.Errorf("HTTP shutdown: %w", err)
		}
		if err := <-result; err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}

func run(ctx context.Context) error {
	if err := config.Load(); err != nil {
		return err
	}
	if err := config.Validate(); err != nil {
		return fmt.Errorf("invalid configuration: %w", err)
	}
	logging.Init(config.GetLogLevel())
	id.Init()
	db, err := connectDB(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	app, err := httpx.NewApplication(ctx, db)
	if err != nil {
		return err
	}
	defer app.Close()
	logging.L().WithField("port", config.GetPort()).Info("server_starting")
	return serve(ctx, newHTTPServer(app.Router))
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx)
	stop()
	if err != nil {
		log.Printf("server stopped: %v", err)
		os.Exit(1)
	}
}
