// Command planner is the family planner's backend: serve (default; --port for another port than 8000), healthcheck,
// openapi, backup <path|-> and restore <path|-> (a consistent copy of the database and back, for the update script).
package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/frankandreas/family-hub/go/hub"

	"github.com/frankandreas/family-planner/backend-go/internal/api"
	"github.com/frankandreas/family-planner/backend-go/internal/config"
	"github.com/frankandreas/family-planner/backend-go/internal/crypto"
	"github.com/frankandreas/family-planner/backend-go/internal/db"
	"github.com/frankandreas/family-planner/backend-go/internal/scheduler"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "planner:", err)
		stop()
		os.Exit(1)
	}
}

// run is the command in args (serve when there is none) with its arguments.
func run(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	cmd := "serve"
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "serve":
		return serve(ctx, args)
	case "healthcheck":
		return healthcheck(args)
	case "openapi":
		return openapi(stdout)
	case "backup":
		return backup(args, stdout)
	case "restore":
		return restore(args, stdin)
	}
	return fmt.Errorf("unknown command %q (serve, healthcheck, openapi, backup, restore)", cmd)
}

// serve runs the backend until ctx ends (the stop signal).
func serve(ctx context.Context, args []string) error {
	addr, err := serveAddr(args)
	if err != nil {
		return err
	}
	if err := config.CheckTZ(); err != nil {
		return err
	}
	// Without the key the stored calendar logins can't be read: refuse to start, saying how to make one
	if _, err := crypto.LoadKey(); err != nil {
		return err
	}
	hubClient := &hub.Client{DefaultAppKey: "planner"}
	// Addresses and the key's name only: never a token
	slog.Info(fmt.Sprintf("Family hub: %s (logins at %s, app key %s)", hubClient.HubURL(), hubClient.PublicURL(), hubClient.AppKey()))
	conn, err := db.Open(databaseURL())
	if err != nil {
		return err
	}
	defer conn.Close() // for a start that fails; app.serve closes it itself
	// Before the database is changed: a start that can't serve leaves it alone
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	defer listener.Close() // for a start that fails, as above
	if err := db.Setup(conn, config.DataDir()); err != nil {
		return err
	}
	return (&app{conn: conn, handler: api.New(api.Deps{DB: conn, Hub: hubClient})}).serve(ctx, listener, stopWithin)
}

// stopWithin is how long the HTTP server may take to finish its requests. The scheduler's Stop runs beside it and may take
// up to 30 s (scheduler.StopTimeout), so the compose file needs stop_grace_period: 40s; Docker's 10 s would kill the app.
const stopWithin = 8 * time.Second

// detachedWithin is how long after that a request that outlives its client may take to finish its write.
const detachedWithin = 25 * time.Second

// app is the running app: the handler, and the database it uses.
type app struct {
	conn    *sql.DB
	handler http.Handler
}

// serve answers the listener's requests until ctx ends. Then it takes no more, lets those running finish within grace,
// and in the same time lets the scheduler's running sync finish (up to scheduler.StopTimeout), and closes the database
// last. The scheduler runs from the start, unless SYNC_DISABLED=1.
func (a *app) serve(ctx context.Context, listener net.Listener, grace time.Duration) error {
	srv := &http.Server{Handler: a.handler, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 120 * time.Second}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(listener) }()
	scheduler.Start(a.conn)
	var failed error
	select {
	case failed = <-served:
	case <-ctx.Done():
	}
	// The sync is told to stop first, and takes its time while the requests finish
	stopped := make(chan struct{})
	go func() {
		scheduler.Stop()
		close(stopped)
	}()
	stopping, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	// Shutdown makes Serve return at once: it is Shutdown that is waited for
	if err := srv.Shutdown(stopping); err != nil {
		slog.Warn("Requests were still running at the stop and are cut off")
		srv.Close()
	}
	if errors.Is(failed, http.ErrServerClosed) {
		failed = nil
	}
	// A request cut off above may still be writing (add-source after a slow Discover, a manual sync): wait for it, within the
	// grace Docker gives (stop_grace_period 40 s: 8 s of Shutdown, then this)
	if !api.WaitIdle(detachedWithin) {
		slog.Warn("Requests were still writing at the stop and are given up")
	}
	<-stopped // the database stays open until the sync has ended or been given up
	return errors.Join(failed, a.conn.Close())
}

// databaseURL is DATABASE_URL: unset means the default, an empty value is taken as it is (as Python's os.getenv does).
func databaseURL() string {
	url, ok := os.LookupEnv("DATABASE_URL")
	if !ok {
		url = "sqlite:///./data/planner.db"
	}
	return url
}

// backup writes a consistent copy of the database to the path given, or to out for "-" (the update script's backup).
func backup(args []string, out io.Writer) error {
	if len(args) != 1 {
		return errors.New("usage: planner backup <path|->")
	}
	return db.Backup(databaseURL(), args[0], out)
}

// restore puts a backup back, from the path given or from in for "-"; the server must be stopped.
func restore(args []string, in io.Reader) error {
	if len(args) != 1 {
		return errors.New("usage: planner restore <path|->")
	}
	return db.Restore(databaseURL(), args[0], in)
}

// serveAddr reads serve's options: the port, 8000 unless --port says otherwise (the browser tests run it on another).
func serveAddr(args []string) (string, error) {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	port := flags.Int("port", 8000, "the port to listen on")
	if err := flags.Parse(args); err != nil {
		return "", err
	}
	if flags.NArg() > 0 {
		return "", errors.New("serve takes no arguments, only --port")
	}
	if *port < 1 || *port > 65535 {
		return "", fmt.Errorf("--port %d is no port", *port)
	}
	return fmt.Sprintf(":%d", *port), nil
}

// healthcheck exits 0 when the running server answers /health (for the compose healthcheck). It takes serve's options,
// so the same --port asks the server that serve started.
func healthcheck(args []string) error {
	addr, err := serveAddr(args)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get("http://localhost" + addr + "/health")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("health answered %s", resp.Status)
	}
	return nil
}

// openapi prints the API's OpenAPI document, with every type of the API.
func openapi(out io.Writer) error {
	doc, err := api.Document()
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, string(doc))
	return err
}
