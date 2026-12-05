package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/k7airos/jinx-agent/internal/config"
	"github.com/k7airos/jinx-agent/internal/llm"
	"github.com/k7airos/jinx-agent/internal/memory"
	"github.com/k7airos/jinx-agent/internal/runtime"
	"github.com/k7airos/jinx-agent/internal/server"
	"github.com/k7airos/jinx-agent/internal/skills"
	"github.com/k7airos/jinx-agent/internal/tools"
	"github.com/k7airos/jinx-agent/internal/version"
)

func run(ctx context.Context, argv []string, output io.Writer) error {
	var (
		configPath  string
		checkConfig bool
		showVersion bool
	)
	fs := flag.NewFlagSet("jinx-agent", flag.ContinueOnError)
	fs.SetOutput(output)
	fs.StringVar(&configPath, "config", "", "path to agent JSON configuration (required)")
	fs.BoolVar(&checkConfig, "check-config", false, "validate configuration and exit without binding ports")
	fs.BoolVar(&showVersion, "version", false, "print version metadata and exit")
	if err := fs.Parse(argv); err != nil {
		return err
	}
	if showVersion {
		info := version.Current()
		_, err := fmt.Fprintf(output, "jinx-agent version=%s commit=%s build_time=%s\n", info.Version, info.Commit, info.BuildTime)
		return err
	}
	if fs.NArg() != 0 || configPath == "" {
		return errors.New("explicit -config is required")
	}
	cfg, err := config.LoadFile(configPath)
	if err != nil {
		return err
	}
	if checkConfig {
		_, err := fmt.Fprintln(output, "configuration valid")
		return err
	}

	llmClient, err := llm.NewOpenAIClient(llm.Options{
		BaseURL:          cfg.LLM.BaseURL,
		APIKeyEnv:        cfg.LLM.APIKeyEnv,
		DefaultMaxTokens: cfg.LLM.DefaultMaxTokens,
		Timeout:          time.Duration(cfg.LLM.TimeoutSec) * time.Second,
		OmitToolChoice:   cfg.LLM.OmitToolChoice,
	})
	if err != nil {
		return err
	}
	skillReg, err := skills.Load(cfg.Skills.Dirs, cfg.Skills.MaxSkillBytes, cfg.Skills.MaxTotalBytes)
	if err != nil {
		return err
	}
	toolReg := tools.NewRegistry()
	if cfg.Tools.WebSearch.Enabled && cfg.Tools.WebSearch.Provider != "disabled" {
		ws, err := tools.NewWebSearchTool(cfg.Tools.WebSearch, nil)
		if err != nil {
			return err
		}
		if err := toolReg.Register(ws); err != nil {
			return err
		}
	}
	if cfg.Tools.WebFetch.Enabled {
		wf, err := tools.NewWebFetchTool(cfg.Tools.WebFetch)
		if err != nil {
			return err
		}
		if err := toolReg.Register(wf); err != nil {
			return err
		}
	}
	for _, mcpCfg := range cfg.Tools.ReadOnlyMCP {
		discovered, err := tools.DiscoverReadOnlyMCPTools(ctx, mcpCfg, nil)
		if err != nil {
			log.Printf("warning: read-only MCP %q unavailable at startup: %v", mcpCfg.ID, err)
			continue
		}
		for _, t := range discovered {
			if err := toolReg.Register(t); err != nil {
				log.Printf("warning: skipped MCP tool %q: %v", t.Name(), err)
			}
		}
	}

	var memProvider memory.Provider = memory.NewNoneProvider()
	switch cfg.Memory.Provider {
	case "hindsight":
		hp, err := memory.NewHindsightProvider(cfg.Memory, nil)
		if err != nil {
			return err
		}
		memProvider = hp
	case "file":
		fp, err := memory.NewFileProvider(cfg.Memory)
		if err != nil {
			return err
		}
		memProvider = fp
	}
	defer func() { _ = memProvider.Close() }()

	engine, err := runtime.NewEngine(cfg, llmClient, skillReg, toolReg, memProvider)
	if err != nil {
		return err
	}
	srv := server.New(engine)

	listener, err := net.Listen("tcp", cfg.Server.ListenAddr)
	if err != nil {
		return err
	}
	defer listener.Close()

	httpServer := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       time.Duration(cfg.Server.ReadTimeoutSec) * time.Second,
		WriteTimeout:      time.Duration(cfg.Server.WriteTimeoutSec) * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}

	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		select {
		case <-ctx.Done():
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = httpServer.Shutdown(shutdownCtx)
		case <-done:
		}
	}()

	log.Printf("jinx-agent listening on %s (readOnly=true, memory=%s, skills=%d)", listener.Addr(), memProvider.Name(), skillReg.Count())
	err = httpServer.Serve(listener)
	close(done)
	<-stopped
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stderr)
	cancel()
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		log.Print(err)
		os.Exit(1)
	}
}
