// Command check-agent is GitStack's reference check agent: a webhook
// builder that reviews each change with Claude, using a prompt from the
// repo. See README.md.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/alethi-dev/gitstack/contrib/check-agent/checkagent"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	cfg, err := checkagent.LoadConfig(os.Getenv)
	if err != nil {
		logger.Error("check-agent: configuration", "err", err)
		os.Exit(2)
	}
	agent, err := checkagent.New(cfg, nil, logger)
	if err != nil {
		logger.Error("check-agent: configuration", "err", err)
		os.Exit(2)
	}
	mux := http.NewServeMux()
	mux.Handle("POST /", agent)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	srv := &http.Server{Addr: cfg.Listen, Handler: mux, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		logger.Info("check-agent: listening", "addr", cfg.Listen, "model", cfg.Model, "gitstack", cfg.GitStackURL)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("check-agent: serve", "err", err)
			os.Exit(1)
		}
	}()
	<-ctx.Done()
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdown)
	// Work in progress reports what it can before its deadline; a
	// restart that cuts it short leaves those checks to time out.
	done := make(chan struct{})
	go func() { agent.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		logger.Warn("check-agent: stopped with requests still running")
	}
}
