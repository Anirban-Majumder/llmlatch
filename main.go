// Command llmlatch shares local LLM servers with your deployed apps, and drops
// everyone else.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/Anirban-Majumder/llmlatch/internal/config"
	"github.com/Anirban-Majumder/llmlatch/internal/identity"
	"github.com/Anirban-Majumder/llmlatch/internal/proxy"
	"github.com/Anirban-Majumder/llmlatch/internal/setup"
)

// version is set by the release build.
var version = ""

const usage = `llmlatch shares your local LLM server with your deployed apps, and nobody else.

  llmlatch init               create a config by answering a few questions
  llmlatch serve              run it
  llmlatch service install    run it in the background (also: uninstall, status)
  llmlatch check              test the config, the login providers and your LLM servers
  llmlatch keygen NAME        create a key for an app on a platform without identity
  llmlatch token              sign a token with LLMLATCH_KEY, to try things with curl
  llmlatch where              print where the config is
  llmlatch version

Add --help to a command for its options.
`

func main() {
	err := run(context.Background(), os.Args[1:])
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "llmlatch:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		fmt.Print(usage)
		return nil
	}
	command, args := args[0], args[1:]
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	configFile := fs.String("config", config.Find(), "config file")
	parse := func() error {
		if err := fs.Parse(args); err != nil {
			return err
		}
		if fs.NArg() > 0 {
			return fmt.Errorf("unexpected %q; to choose a config file, use --config FILE", fs.Arg(0))
		}
		return nil
	}

	switch command {
	case "init":
		return setup.Init(ctx, args, os.Stdin, os.Stdout)
	case "serve":
		if err := parse(); err != nil {
			return err
		}
		return serve(ctx, *configFile)
	case "check":
		if err := parse(); err != nil {
			return err
		}
		return check(ctx, *configFile)
	case "service":
		action := ""
		if len(args) > 0 {
			action, args = args[0], args[1:]
		}
		if err := parse(); err != nil {
			return err
		}
		return setup.Service(action, *configFile, os.Stdout)
	case "where":
		if err := parse(); err != nil {
			return err
		}
		fmt.Println(*configFile)
		return nil
	case "keygen":
		return keygen(args)
	case "token":
		return token(args)
	case "version", "--version", "-v":
		fmt.Println("llmlatch", currentVersion())
		return nil
	case "help", "--help", "-h":
		fmt.Print(usage)
		return nil
	}
	return fmt.Errorf("unknown command %q\n\n%s", command, usage)
}

func currentVersion() string {
	if version != "" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "(unknown)"
}

func serve(ctx context.Context, configFile string) error {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Easy to read in a terminal, easy to search in a log collector.
	if s, err := os.Stdout.Stat(); err == nil && s.Mode()&os.ModeCharDevice != 0 {
		slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, nil)))
	} else {
		slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	}

	cfg, err := config.Load(configFile)
	if err != nil {
		return err
	}
	verifier, err := identity.New(ctx, cfg)
	if err != nil {
		return err
	}
	handler, err := proxy.New(cfg, verifier)
	if err != nil {
		return err
	}
	if !config.IsLoopback(cfg.Listen) {
		slog.Warn("listening beyond this machine without HTTPS; put a tunnel or a reverse proxy in front", "address", cfg.Listen)
	}

	// Opening the port only once the keys are here avoids refusing real apps
	// right after a restart. If an issuer is down, start anyway and keep trying.
	wait, cancel := context.WithTimeout(ctx, 10*time.Second)
	if err := verifier.Wait(wait); err != nil && ctx.Err() == nil {
		slog.Error("starting without some signing keys; those apps are refused until they load", "error", err)
	}
	cancel()

	if cfg.Health != "" && !config.IsLoopback(cfg.Health) {
		slog.Warn("the health check can be reached from other machines", "address", cfg.Health)
	}

	servers := []*http.Server{{
		Addr:    cfg.Listen,
		Handler: handler,
		// No ReadTimeout or WriteTimeout: they would cut long streamed answers.
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    32 << 10,
		// Without this, Go answers "OPTIONS *" itself, even to strangers.
		DisableGeneralOptionsHandler: true,
		ErrorLog:                     slog.NewLogLogger(slog.Default().Handler(), slog.LevelWarn),
	}}
	if cfg.Health != "" {
		mux := http.NewServeMux()
		mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithTimeout(r.Context(), 10*time.Millisecond)
			defer cancel()
			if err := verifier.Wait(ctx); err != nil {
				http.Error(w, err.Error(), http.StatusServiceUnavailable)
				return
			}
			fmt.Fprintln(w, "ok")
		})
		servers = append(servers, &http.Server{Addr: cfg.Health, Handler: mux, ReadHeaderTimeout: 10 * time.Second})
	}

	failed := make(chan error, len(servers))
	for _, s := range servers {
		l, err := net.Listen("tcp", s.Addr)
		if err != nil {
			return err
		}
		go func() { failed <- s.Serve(l) }()
	}
	slog.Info("listening", "address", cfg.Listen, "version", currentVersion(), "apps", len(cfg.Apps), "services", len(cfg.Services))

	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	stop() // a second Ctrl-C ends it at once
	slog.Info("finishing open requests")
	drain, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if servers[0].Shutdown(drain) != nil {
		slog.Warn("ending requests that are still running")
		servers[0].Close()
	}
	return nil
}

// check tests everything serve depends on and reports each part.
func check(ctx context.Context, configFile string) error {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	cfg, err := config.Load(configFile)
	if err != nil {
		return err
	}
	fmt.Println("ok    config", configFile)
	problems := 0
	report := func(what string, err error) {
		if err != nil {
			problems++
			fmt.Printf("FAIL  %s: %v\n", what, err)
			return
		}
		fmt.Println("ok   ", what)
	}

	verifier, err := identity.New(ctx, cfg)
	if err == nil {
		wait, cancel := context.WithTimeout(ctx, 10*time.Second)
		err = verifier.Wait(wait)
		cancel()
	}
	report("login providers and keys", err)

	for _, s := range cfg.Services {
		probe, cancel := context.WithTimeout(ctx, 10*time.Second)
		report("service "+s.Name+" at "+s.Upstream, proxy.Probe(probe, s))
		cancel()
	}
	if problems > 0 {
		return fmt.Errorf("%d problem(s) found", problems)
	}
	return nil
}

func keygen(args []string) error {
	if len(args) != 1 || args[0] == "" || args[0][0] == '-' {
		return errors.New("usage: llmlatch keygen NAME")
	}
	secret, public, err := identity.GenerateKey(args[0])
	if err != nil {
		return err
	}
	fmt.Printf(`Add this to apps in the llmlatch config:

  - name: %s
    public_key: %s

Give this to the app as LLMLATCH_KEY. It is secret, and shown only once:

  %s
`, args[0], public, secret)
	return nil
}

func token(args []string) error {
	fs := flag.NewFlagSet("token", flag.ContinueOnError)
	audience := fs.String("audience", "", "the audience in the llmlatch config")
	life := fs.Duration("life", 5*time.Minute, "how long the token is valid, at most 9m")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if os.Getenv("LLMLATCH_KEY") == "" || *audience == "" {
		return errors.New("set LLMLATCH_KEY, and pass --audience")
	}
	t, err := identity.SignToken(os.Getenv("LLMLATCH_KEY"), *audience, *life)
	if err != nil {
		return err
	}
	fmt.Println(t)
	return nil
}
