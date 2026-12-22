package notifier

import (
	"context"
	"errors"
	"fmt"
	"log"
	stdhttp "net/http"
	"os/signal"
	"sync"
	"syscall"
	"time"

	tls_client "github.com/bogdanfinn/tls-client"
	"github.com/bogdanfinn/tls-client/profiles"
)

func Run() {
	state, err := openStore(databaseFile)
	if err != nil {
		log.Fatal(err)
	}
	defer state.close()

	cfg, webAddr, err := loadConfig(state)
	if err != nil {
		log.Fatal(err)
	}

	pendingCount, err := state.pendingCount()
	if err != nil {
		log.Fatal(err)
	}
	pages, err := state.pages()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("Loaded %d pages and %d pending notifications\n", len(pages), pendingCount)
	if len(pages) == 0 {
		fmt.Println("No pages configured in notifier.db")
	}

	reportConfigIssues(&cfg, pages, state)

	cfgMgr := newConfigManager(cfg, state)
	ctrl := newCheckController()

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	jar := tls_client.NewCookieJar()
	options := []tls_client.HttpClientOption{
		tls_client.WithTimeoutSeconds(30),
		tls_client.WithClientProfile(profiles.Chrome_150),
		tls_client.WithCookieJar(jar),
	}

	client, err := tls_client.NewHttpClient(tls_client.NewNoopLogger(), options...)
	if err != nil {
		log.Println(err)
		return
	}

	var server *stdhttp.Server
	if webAddr != "" {
		server = &stdhttp.Server{
			Addr:              webAddr,
			Handler:           newConfigHandler(state, cfgMgr, ctrl),
			ReadHeaderTimeout: 5 * time.Second,
		}
		go func() {
			fmt.Printf("Configuration UI: http://%s\n", webAddr)
			if err := server.ListenAndServe(); err != nil && !errors.Is(err, stdhttp.ErrServerClosed) {
				fmt.Printf("Configuration server error: %v\n", err)
			}
		}()
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		runChecker(ctx, client, cfgMgr, state, ctrl)
	}()

	<-ctx.Done()
	fmt.Println("\nShutting down gracefully...")
	if server != nil {
		shutdownCtx, stopShutdown := context.WithTimeout(context.Background(), 2*time.Second)
		server.Shutdown(shutdownCtx)
		stopShutdown()
	}
	wg.Wait()
}
