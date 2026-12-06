package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/spf13/viper"
)

func TestGracefulShutdownDrainsInflightRequest(t *testing.T) {
	viper.Set("HTTP_SHUTDOWN_TIMEOUT", "2s")
	t.Cleanup(viper.Reset)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	entered, release := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
		_, _ = io.WriteString(w, "completed")
	})}
	t.Cleanup(func() { _ = server.Close() })
	done := make(chan error, 1)
	go func() { done <- serveOnListener(ctx, server, listener) }()
	response := make(chan error, 1)
	client := &http.Client{Timeout: 3 * time.Second}
	go func() {
		resp, err := client.Get("http://" + listener.Addr().String())
		if err != nil {
			response <- err
			return
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err == nil && string(body) != "completed" {
			err = io.ErrUnexpectedEOF
		}
		response <- err
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("request did not enter handler")
	}
	cancel()
	select {
	case err := <-done:
		close(release)
		t.Fatalf("server exited before in-flight response completed: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	if err := <-response; err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("shutdown did not complete")
	}
}

func TestConnectDBReturnsSanitizedErrors(t *testing.T) {
	viper.Set("DB_DSN", "not-a-dsn://user:private-password@localhost/db")
	t.Cleanup(viper.Reset)
	if db, err := connectDB(context.Background()); db != nil || err == nil || strings.Contains(err.Error(), "private-password") {
		t.Fatalf("db=%v error=%v", db, err)
	}
	viper.Set("DB_DSN", "postgres://user:private-password@127.0.0.1:1/db?sslmode=disable")
	viper.Set("DB_CONNECT_TIMEOUT", "100ms")
	if db, err := connectDB(context.Background()); db != nil || err == nil || strings.Contains(err.Error(), "private-password") {
		t.Fatalf("db=%v error=%v", db, err)
	}
}
