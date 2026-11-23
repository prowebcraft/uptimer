// Command uptimer is a lightweight uptime monitor (HTTP(S) + VLESS) with Telegram notifications.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata" // TZ support in minimal images

	"golang.org/x/crypto/bcrypt"

	"uptimer/internal/checker"
	"uptimer/internal/config"
	"uptimer/internal/notify"
	"uptimer/internal/scheduler"
	"uptimer/internal/store"
	"uptimer/internal/web"
)

// version is set at build time: -ldflags "-X main.version=v1.2.3".
var version = "dev"

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "version":
			fmt.Println(version)
			return
		case "hash-password": // uptimer hash-password <password>
			if len(os.Args) != 3 {
				fmt.Fprintln(os.Stderr, "usage: uptimer hash-password <password>")
				os.Exit(2)
			}
			h, err := bcrypt.GenerateFromPassword([]byte(os.Args[2]), bcrypt.DefaultCost)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			fmt.Println(string(h))
			return
		case "healthcheck": // used by Docker HEALTHCHECK in distroless image
			addr := os.Getenv("LISTEN_ADDR")
			if addr == "" || addr[0] == ':' {
				addr = "127.0.0.1" + addr
				if addr == "127.0.0.1" {
					addr += ":8080"
				}
			}
			c := http.Client{Timeout: 4 * time.Second}
			resp, err := c.Get("http://" + addr + "/healthz")
			if err != nil || resp.StatusCode != http.StatusOK {
				os.Exit(1)
			}
			return
		}
	}
	if err := run(); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel})))
	slog.Info("uptimer starting", "version", version)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(ctx, cfg.DBDSN)
	if err != nil {
		return err
	}
	defer st.Close()

	dispatcher := notify.NewDispatcher(notify.NewTelegram(cfg.TelegramAPIURL))
	go dispatcher.Run(ctx)

	vless := checker.NewVLESSPool()
	defer vless.Close()
	sched := scheduler.New(st, checker.New(vless), vless, dispatcher, cfg.MaxConcurrentChecks,
		time.Duration(cfg.RetentionDays)*24*time.Hour, cfg.Location)
	if err := sched.Start(ctx); err != nil {
		return err
	}

	srv, err := web.New(cfg, st, sched, dispatcher)
	if err != nil {
		return err
	}
	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
	errCh := make(chan error, 1)
	go func() {
		slog.Info("http server listening", "addr", cfg.ListenAddr)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case <-ctx.Done():
	case err := <-errCh:
		stop()
		return err
	}
	slog.Info("shutting down")
	shCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shCtx)
	sched.Wait()
	dispatcher.Wait()
	return nil
}
