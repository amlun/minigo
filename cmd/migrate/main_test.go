package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"flag"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/spf13/viper"
)

func TestParseArgs(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want options
	}{
		{"default", nil, options{"up", "migrations", 5 * time.Minute}},
		{"alias", []string{"migrate"}, options{"migrate", "migrations", 5 * time.Minute}},
		{"flags after", []string{"status", "--dir", "dir with spaces", "--timeout", "2m"}, options{"status", "dir with spaces", 2 * time.Minute}},
		{"flags before", []string{"--timeout=30s", "--dir=custom", "rollback"}, options{"rollback", "custom", 30 * time.Second}},
		{"mixed flags", []string{"--dir", "custom", "up", "--timeout", "1m"}, options{"up", "custom", time.Minute}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseArgs(tc.args, io.Discard)
			if err != nil || got != tc.want {
				t.Fatalf("options=%+v err=%v want=%+v", got, err, tc.want)
			}
		})
	}
	for _, args := range [][]string{
		{"unexpected"}, {"up", "rollback"}, {"--unknown"}, {"--dir"}, {"--dir="},
		{"--timeout", "bad"}, {"--timeout=0s"}, {"--timeout=-1s"}, {"--", "--unknown"},
	} {
		if opts, err := parseArgs(args, io.Discard); err == nil {
			t.Fatalf("invalid arguments %v accepted: %+v", args, opts)
		}
	}
}

func TestHelpAndInvalidCommandsDoNotNeedConfiguration(t *testing.T) {
	t.Setenv("DB_DSN", "")
	var output bytes.Buffer
	if err := run(context.Background(), []string{"--help"}, &output); err != nil || !strings.Contains(output.String(), "Usage:") {
		t.Fatalf("help=%q err=%v", output.String(), err)
	}
	if _, err := parseArgs([]string{"-h"}, io.Discard); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("-h error=%v", err)
	}
	if err := run(context.Background(), []string{"invalid"}, io.Discard); err == nil || !strings.Contains(err.Error(), "unknown command") {
		t.Fatalf("invalid command error=%v", err)
	}
}

func TestDatabaseConnectionCancellationInterruptsHandshakeAndPing(t *testing.T) {
	for _, stage := range []string{"handshake", "ping"} {
		t.Run(stage, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = listener.Close() })
			if err := listener.(*net.TCPListener).SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
				t.Fatal(err)
			}
			viper.Reset()
			t.Cleanup(viper.Reset)
			viper.Set("DB_DSN", "postgres://postgres@"+listener.Addr().String()+"/postgres?sslmode=disable")
			viper.Set("DB_CONNECT_TIMEOUT", "10s")
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			done := make(chan error, 1)
			go func() {
				db, err := openDatabase(ctx)
				if db != nil {
					_ = db.Close()
				}
				done <- err
			}()
			socket, err := listener.Accept()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = socket.Close() })
			if err := socket.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
				t.Fatal(err)
			}
			// Consume the PostgreSQL startup packet, then leave the driver
			// blocked either on authentication or on its first SELECT 1.
			var startupLength [4]byte
			if _, err := io.ReadFull(socket, startupLength[:]); err != nil {
				t.Fatal(err)
			}
			size := binary.BigEndian.Uint32(startupLength[:])
			if size < 8 || size > 4096 {
				t.Fatalf("unexpected startup packet length %d", size)
			}
			if _, err := io.CopyN(io.Discard, socket, int64(size)-4); err != nil {
				t.Fatal(err)
			}
			if stage == "ping" {
				// AuthenticationOk followed by ReadyForQuery is sufficient
				// for pgdriver to finish startup and issue its ping query.
				if _, err := socket.Write([]byte{'R', 0, 0, 0, 8, 0, 0, 0, 0, 'Z', 0, 0, 0, 5, 'I'}); err != nil {
					t.Fatal(err)
				}
				var queryHeader [5]byte
				if _, err := io.ReadFull(socket, queryHeader[:]); err != nil {
					t.Fatal(err)
				}
				size := binary.BigEndian.Uint32(queryHeader[1:])
				if queryHeader[0] != 'Q' || size < 4 || size > 4096 {
					t.Fatalf("unexpected ping query header %v", queryHeader)
				}
				if _, err := io.CopyN(io.Discard, socket, int64(size)-4); err != nil {
					t.Fatal(err)
				}
			}
			cancel()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("canceled connection error = %v, want context.Canceled", err)
				}
			case <-time.After(time.Second):
				t.Fatal("connection cancellation waited for DB_CONNECT_TIMEOUT")
			}
		})
	}
}

func TestDatabaseConfigurationErrorsDoNotExposeCredentials(t *testing.T) {
	for _, tc := range []struct {
		name, dsn, timeout, want string
	}{
		{"missing", "", "5s", "DB_DSN is required"},
		{"invalid scheme", "https://private:secret@example.com/db", "5s", "PostgreSQL connection URL"},
		{"invalid escape", "postgres://private:secret%@localhost/db", "5s", "PostgreSQL connection URL"},
		{"empty user", "postgres://:secret@localhost/db", "5s", "PostgreSQL connection URL"},
		{"invalid driver option", "postgres://private:secret@localhost/db?sslmode=invalid", "5s", "invalid DB_DSN"},
		{"bad timeout", "postgres://private:secret@localhost/db", "oops", "DB_CONNECT_TIMEOUT"},
		{"zero timeout", "postgres://private:secret@localhost/db", "0s", "DB_CONNECT_TIMEOUT"},
		{"connection error", "unix://postgres/nonexistent/minigo-migration-test.sock?sslmode=disable", "100ms", "database connection failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			viper.Reset()
			t.Cleanup(viper.Reset)
			viper.Set("DB_DSN", tc.dsn)
			viper.Set("DB_CONNECT_TIMEOUT", tc.timeout)
			// These are server-only settings, not migration requirements.
			viper.Set("ENV", "prod")
			viper.Set("JWT_SECRET", "")
			viper.Set("PORT", "invalid")
			db, err := openDatabase(context.Background())
			if db != nil {
				db.Close()
				t.Fatal("invalid configuration unexpectedly opened a database")
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "private") {
				t.Fatalf("error=%v want substring=%q without credentials", err, tc.want)
			}
		})
	}
}
