//go:build e2e

// Command replicas takes the place of aiplex-api when the end-to-end suite runs
// with E2E_REPLICAS. It starts that many API processes on one PostgreSQL schema
// and sends each request to the next one, like a load balancer. A test that
// passes behind it needs nothing that only one process knows.
package main

import (
	"context"
	"database/sql"
	"fmt"
	"hash/fnv"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/vamsiramakrishnan/aiplex/internal/devstack"
)

func main() {
	log.SetPrefix("replicas: ")
	binary, env := os.Getenv("E2E_REPLICA_BINARY"), os.Environ()
	n, err := strconv.Atoi(os.Getenv("E2E_REPLICAS"))
	if err != nil || n < 1 || binary == "" {
		log.Fatal("set E2E_REPLICAS to a number and E2E_REPLICA_BINARY to a path")
	}
	switch os.Getenv("AIPLEX_STORAGE_BACKEND") {
	case "":
		database, err := schemaURL()
		if err != nil {
			log.Fatal(err)
		}
		env = append(env, "AIPLEX_STORAGE_BACKEND=postgres", "AIPLEX_DATABASE_URL="+database)
	case "postgres":
	default: // One process owns a SQLite file or its own memory.
		log.Fatal(syscall.Exec(binary, append([]string{binary}, os.Args[1:]...), env))
	}
	code, err := run(binary, n, env)
	if err != nil {
		log.Print(err)
		code = 1
	}
	os.Exit(code)
}

// schemaURL names a schema of this stack's own. A restarted stack runs in the
// same directory and finds its data again.
func schemaURL() (string, error) {
	directory, err := os.Getwd()
	if err != nil {
		return "", err
	}
	hash := fnv.New64a()
	_, _ = io.WriteString(hash, directory)
	schema := fmt.Sprintf("%s_%x", os.Getenv("E2E_SCHEMA"), hash.Sum64())
	address, err := url.Parse(os.Getenv("E2E_DATABASE_URL"))
	if err != nil {
		return "", err
	}
	db, err := sql.Open("pgx", address.String())
	if err != nil {
		return "", err
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec("CREATE SCHEMA IF NOT EXISTS " + schema); err != nil {
		return "", err
	}
	query := address.Query()
	query.Set("search_path", schema)
	address.RawQuery = query.Encode()
	return address.String(), nil
}

// run serves PORT with n replicas until a signal arrives or a replica ends by
// itself, and returns the first exit code that is not 0.
func run(binary string, n int, env []string) (code int, err error) {
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	go endWithParent(ctx, cancel)

	exits := make(chan int, n)
	var replicas []*exec.Cmd
	defer func() {
		for _, replica := range replicas {
			_ = replica.Process.Signal(syscall.SIGTERM)
		}
		for range replicas {
			if exit := <-exits; code == 0 {
				code = exit
			}
		}
	}()
	var origins []*url.URL
	for range n {
		port, err := devstack.FreePort()
		if err != nil {
			return 1, err
		}
		replica := exec.Command(binary, os.Args[1:]...)
		replica.Stdout, replica.Stderr = os.Stdout, os.Stderr
		replica.Env = append(slices.Clone(env), "PORT="+strconv.Itoa(port), "AIPLEX_EXIT_WITH_PARENT="+strconv.Itoa(os.Getpid()))
		if err := replica.Start(); err != nil {
			return 1, err
		}
		replicas = append(replicas, replica)
		origins = append(origins, &url.URL{Scheme: "http", Host: "127.0.0.1:" + strconv.Itoa(port)})
		go func() {
			_ = replica.Wait()
			exits <- max(replica.ProcessState.ExitCode(), 0)
			cancel() // The others do not go on without it.
		}()
	}
	for _, origin := range origins {
		if !ready(ctx, origin) {
			return 0, nil
		}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:"+os.Getenv("PORT"))
	if err != nil {
		return 1, err
	}
	server := &http.Server{Handler: balance(origins), ErrorLog: log.New(io.Discard, "", 0), ReadHeaderTimeout: time.Minute}
	go func() { _ = server.Serve(listener) }()
	<-ctx.Done()
	_ = listener.Close() // Calls that are open go on until the replicas have ended.
	return 0, nil
}

// endWithParent stops the replicas when the test run was killed.
func endWithParent(ctx context.Context, cancel context.CancelFunc) {
	parent, tick := os.Getppid(), time.NewTicker(time.Second)
	defer tick.Stop()
	for ctx.Err() == nil && os.Getppid() == parent {
		<-tick.C
	}
	cancel()
}

func ready(ctx context.Context, origin *url.URL) bool {
	client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	for ctx.Err() == nil {
		if resp, err := client.Get(origin.JoinPath("readyz").String()); err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return true
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

func balance(origins []*url.URL) http.Handler {
	var turn atomic.Uint64
	return &httputil.ReverseProxy{
		FlushInterval: -1,
		Transport:     &http.Transport{DisableCompression: true, MaxIdleConnsPerHost: 64},
		Rewrite: func(r *httputil.ProxyRequest) {
			origin := origins[turn.Add(1)%uint64(len(origins))]
			r.Out.URL.Scheme, r.Out.URL.Host = origin.Scheme, origin.Host
			// The tests talk to the API itself, so nothing about the way is added
			// or taken away.
			r.Out.Host = r.In.Host
			for _, name := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto"} {
				if values, ok := r.In.Header[name]; ok {
					r.Out.Header[name] = values
				}
			}
		},
		ErrorLog: log.New(io.Discard, "", 0),
		ErrorHandler: func(http.ResponseWriter, *http.Request, error) {
			panic(http.ErrAbortHandler) // As if the API had closed the connection.
		},
	}
}
