package notifier

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
)

type configManager struct {
	mu      sync.RWMutex
	writeMu sync.Mutex
	cfg     Config
	path    string
}

func newConfigManager(cfg Config, path string) *configManager {
	cfg.Settings = cfg.Settings.normalized()
	if cfg.Routes == nil {
		cfg.Routes = make(map[string]Route)
	}
	return &configManager{cfg: cfg, path: path}
}

func (m *configManager) get() Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return cloneConfig(m.cfg)
}

func (m *configManager) update(fn func(*Config) error) error {
	m.writeMu.Lock()
	defer m.writeMu.Unlock()

	cfg := m.get()
	if err := fn(&cfg); err != nil {
		return err
	}
	cfg.Settings = cfg.Settings.normalized()
	if cfg.Routes == nil {
		cfg.Routes = make(map[string]Route)
	}
	if err := saveConfigFile(m.path, cfg); err != nil {
		return err
	}

	m.mu.Lock()
	m.cfg = cfg
	m.mu.Unlock()
	return nil
}

func cloneConfig(c Config) Config {
	clone := c
	clone.Routes = make(map[string]Route, len(c.Routes))
	for key, route := range c.Routes {
		clone.Routes[key] = cloneRoute(route)
	}
	return clone
}

func cloneRoute(route Route) Route {
	clone := route
	if route.System != nil {
		v := *route.System
		clone.System = &v
	}
	clone.Email = append([]string(nil), route.Email...)
	clone.Telegram = append([]string(nil), route.Telegram...)
	return clone
}

func saveConfigFile(path string, cfg Config) error {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".config-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

func loadConfig() (Config, string, string, error) {
	var cfg Config

	configPath := flag.String("config", "config.json", "path to JSON config file")
	webAddr := flag.String("web", "127.0.0.1:8080", "address for configuration web UI (empty to disable)")
	emailHost := flag.String("email-host", "", "SMTP server host")
	emailPort := flag.Int("email-port", 0, "SMTP server port")
	emailUsername := flag.String("email-username", "", "SMTP username")
	emailPassword := flag.String("email-password", "", "SMTP password")
	emailFrom := flag.String("email-from", "", "email sender address")
	telegramToken := flag.String("telegram-token", "", "Telegram bot token")
	flag.Parse()

	configExplicit := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "config" {
			configExplicit = true
		}
	})

	data, err := os.ReadFile(*configPath)
	if err == nil {
		if err := json.Unmarshal(data, &cfg); err != nil {
			return cfg, *configPath, *webAddr, fmt.Errorf("parse %s: %w", *configPath, err)
		}
		fmt.Printf("Loaded config from %s\n", *configPath)
	} else if configExplicit || !errors.Is(err, os.ErrNotExist) {
		return cfg, *configPath, *webAddr, fmt.Errorf("read %s: %w", *configPath, err)
	} else {
		fmt.Printf("Config file %s not found; using environment variables and flags\n", *configPath)
	}
	if cfg.Routes == nil {
		cfg.Routes = make(map[string]Route)
	}

	cfg.Email.Host = envOr("NOTIFIER_EMAIL_HOST", cfg.Email.Host)
	cfg.Email.Username = envOr("NOTIFIER_EMAIL_USERNAME", cfg.Email.Username)
	cfg.Email.Password = envOr("NOTIFIER_EMAIL_PASSWORD", cfg.Email.Password)
	cfg.Email.From = envOr("NOTIFIER_EMAIL_FROM", cfg.Email.From)
	if v := os.Getenv("NOTIFIER_EMAIL_PORT"); v != "" {
		port, err := strconv.Atoi(v)
		if err != nil {
			return cfg, *configPath, *webAddr, fmt.Errorf("invalid NOTIFIER_EMAIL_PORT: %w", err)
		}
		cfg.Email.Port = port
	}
	cfg.Telegram.Token = envOr("NOTIFIER_TELEGRAM_TOKEN", cfg.Telegram.Token)

	if *emailHost != "" {
		cfg.Email.Host = *emailHost
	}
	if *emailPort != 0 {
		cfg.Email.Port = *emailPort
	}
	if *emailUsername != "" {
		cfg.Email.Username = *emailUsername
	}
	if *emailPassword != "" {
		cfg.Email.Password = *emailPassword
	}
	if *emailFrom != "" {
		cfg.Email.From = *emailFrom
	}
	if *telegramToken != "" {
		cfg.Telegram.Token = *telegramToken
	}
	cfg.Settings = cfg.Settings.normalized()

	fmt.Printf("Email configured: %t, Telegram configured: %t, routes: %d\n", cfg.Email.Host != "", cfg.Telegram.Token != "", len(cfg.Routes))

	return cfg, *configPath, *webAddr, nil
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func reportConfigIssues(cfg *Config, pages []PageTarget) {
	for routeURL, route := range cfg.Routes {
		if len(route.Email) > 0 && cfg.Email.Host == "" {
			fmt.Printf("Warning: route %s has email recipients, but email is not configured\n", routeURL)
		}
		if len(route.Telegram) > 0 && cfg.Telegram.Token == "" {
			fmt.Printf("Warning: route %s has Telegram chats, but Telegram is not configured\n", routeURL)
		}
		if route.Script != "" {
			if err := scriptExists(route.Script); err != nil {
				fmt.Printf("Warning: route %s script: %v\n", routeURL, err)
			}
		}
		if routeURL == "*" {
			continue
		}
		found := false
		for _, target := range pages {
			if target.URL == routeURL {
				found = true
				break
			}
		}
		if !found {
			fmt.Printf("Warning: route %s does not match any URL in the database\n", routeURL)
		}
	}
}

// routeFor returns the route for a URL and the config key that matched
func (c *Config) routeFor(pageURL string) (Route, string) {
	if route, ok := c.Routes[pageURL]; ok {
		return route, pageURL
	}
	if route, ok := c.Routes["*"]; ok {
		return route, "*"
	}
	return Route{}, ""
}
