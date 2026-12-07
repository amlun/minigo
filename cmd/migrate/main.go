// migrate applies versioned SQL files using DB_DSN from the environment or .env.
package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"minigo/internal/infrastructure/config"
	"minigo/internal/infrastructure/migration"

	"github.com/uptrace/bun/driver/pgdriver"
)

type options struct {
	command string
	dir     string
	timeout time.Duration
}

func parseArgs(args []string, output io.Writer) (options, error) {
	var opts options
	flags := flag.NewFlagSet("migrate", flag.ContinueOnError)
	flags.SetOutput(output)
	flags.StringVar(&opts.dir, "dir", "migrations", "directory containing ordered SQL files")
	flags.DurationVar(&opts.timeout, "timeout", 5*time.Minute, "total command timeout, including waiting for the migration lock")
	flags.Usage = func() {
		fmt.Fprintln(output, "Usage: migrate [up|migrate|status|rollback] [--dir migrations] [--timeout 5m]")
		fmt.Fprintln(output, "Default command: up. Configuration: DB_DSN and DB_CONNECT_TIMEOUT from the environment or .env.")
		flags.PrintDefaults()
	}
	// Permit flags both before and after the command, without another CLI
	// dependency. Only these two options consume a following argument.
	var flagArgs, commands []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if strings.HasPrefix(arg, "-") {
			flagArgs = append(flagArgs, arg)
			if arg == "--dir" || arg == "-dir" || arg == "--timeout" || arg == "-timeout" {
				if i+1 < len(args) {
					i++
					flagArgs = append(flagArgs, args[i])
				}
			}
		} else {
			commands = append(commands, arg)
		}
	}
	if err := flags.Parse(flagArgs); err != nil {
		return options{}, err
	}
	if flags.NArg() > 0 {
		return options{}, errors.New("unexpected arguments after --; use --help for usage")
	}
	opts.command = "up"
	if len(commands) > 1 {
		return options{}, errors.New("only one command is allowed; use up, status or rollback")
	}
	if len(commands) == 1 {
		opts.command = commands[0]
	}
	if opts.command != "up" && opts.command != "migrate" && opts.command != "status" && opts.command != "rollback" {
		return options{}, fmt.Errorf("unknown command %q; use up, status or rollback", opts.command)
	}
	if strings.TrimSpace(opts.dir) == "" {
		return options{}, errors.New("--dir must not be empty")
	}
	if opts.timeout <= 0 {
		return options{}, errors.New("--timeout must be a positive duration")
	}
	return opts, nil
}

// cancelableConn keeps command cancellation effective during the driver's
// initial handshake and ping, before Runner installs its own cancellation hook.
// Closing the connection also removes the context callback.
type cancelableConn struct {
	net.Conn
	stopCancel func() bool
}

func (c *cancelableConn) Close() error {
	c.stopCancel()
	return c.Conn.Close()
}

// openDatabase validates only migration dependencies. A schema change must not
// require an HTTP port, production JWT secret, file store or Redis connection.
func openDatabase(ctx context.Context) (*sql.DB, error) {
	dsn := config.GetDBDsn()
	if strings.TrimSpace(dsn) == "" {
		return nil, errors.New("DB_DSN is required")
	}
	u, err := url.Parse(dsn)
	if err != nil || u == nil ||
		(u.Scheme != "postgres" && u.Scheme != "postgresql" && (u.Scheme != "unix" || u.Path == "")) ||
		(u.User != nil && u.User.Username() == "") {
		return nil, errors.New("DB_DSN must be a PostgreSQL connection URL (postgres://, postgresql:// or unix://)")
	}
	connectTimeout, err := time.ParseDuration(config.GetString("DB_CONNECT_TIMEOUT"))
	if err != nil || connectTimeout <= 0 {
		return nil, errors.New("DB_CONNECT_TIMEOUT must be a positive duration")
	}
	connector, err := pgdriver.NewDriver().OpenConnector(dsn)
	if err != nil {
		// A driver's parse error may include credentials from the URL.
		return nil, errors.New("invalid DB_DSN; check the PostgreSQL URL and connection options")
	}
	conf := connector.(*pgdriver.Connector).Config()
	conf.DialTimeout = connectTimeout
	// Use the command deadline for long DDL instead of pgdriver's short
	// default socket deadlines. Connection establishment is still bounded.
	conf.ReadTimeout, conf.WriteTimeout = 0, 0
	dial := conf.Dialer
	conf.Dialer = func(dialCtx context.Context, network, addr string) (net.Conn, error) {
		socket, err := dial(dialCtx, network, addr)
		if err != nil {
			return nil, err
		}
		// Keep this callback bound to the command context. The ping context
		// ends when openDatabase returns, but the connection remains in use.
		stopCancel := context.AfterFunc(ctx, func() { _ = socket.Close() })
		return &cancelableConn{Conn: socket, stopCancel: stopCancel}, nil
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	pingCtx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		_ = db.Close()
		return nil, errors.Join(errors.New("database connection failed; check DB_DSN and PostgreSQL availability"), pingCtx.Err())
	}
	return db, nil
}

func run(ctx context.Context, args []string, output io.Writer) error {
	opts, err := parseArgs(args, output)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := config.Load(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, opts.timeout)
	defer cancel()
	db, err := openDatabase(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	return (migration.Runner{DB: db, Dir: opts.dir, Output: output}).Run(ctx, opts.command)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdout)
	stop()
	if err != nil {
		log.Printf("migration failed: %v", err)
		os.Exit(1)
	}
}
