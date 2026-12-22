package notifier

import (
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"sync"
)

type configManager struct {
	mu      sync.RWMutex
	writeMu sync.Mutex
	cfg     Config
	state   *store
}

func newConfigManager(cfg Config, state *store) *configManager {
	cfg.Settings = cfg.Settings.normalized()
	if cfg.Routes == nil {
		cfg.Routes = make(map[string]Route)
	}
	return &configManager{cfg: cfg, state: state}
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
	if err := m.state.saveConfig(cfg); err != nil {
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

func (s *store) loadStoredConfig() (Config, bool, error) {
	var data string
	err := s.db.QueryRow(`SELECT data FROM config WHERE id = 1`).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return Config{}, false, nil
	}
	if err != nil {
		return Config{}, false, err
	}
	var cfg Config
	if err := json.Unmarshal([]byte(data), &cfg); err != nil {
		return Config{}, false, fmt.Errorf("parse stored config: %w", err)
	}
	if cfg.Routes == nil {
		cfg.Routes = make(map[string]Route)
	}
	cfg.Settings = cfg.Settings.normalized()
	return cfg, true, nil
}

func (s *store) saveConfig(cfg Config) error {
	data, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(
		`INSERT INTO config (id, data) VALUES (1, ?) ON CONFLICT(id) DO UPDATE SET data = excluded.data`,
		string(data),
	)
	return err
}

func loadConfig(state *store) (Config, string, error) {
	webAddr := flag.String("web", "127.0.0.1:8080", "address for configuration web UI (empty to disable)")
	emailHost := flag.String("email-host", "", "SMTP server host")
	emailPort := flag.Int("email-port", 0, "SMTP server port")
	emailUsername := flag.String("email-username", "", "SMTP username")
	emailPassword := flag.String("email-password", "", "SMTP password")
	emailFrom := flag.String("email-from", "", "email sender address")
	telegramToken := flag.String("telegram-token", "", "Telegram bot token")
	flag.Parse()

	cfg, ok, err := state.loadStoredConfig()
	if err != nil {
		return Config{}, *webAddr, err
	}
	if ok {
		fmt.Printf("Loaded config from %s\n", databaseFile)
	} else {
		cfg = Config{Routes: make(map[string]Route)}
		fmt.Printf("No config stored in %s yet; using environment variables and flags\n", databaseFile)
	}

	cfg.Email.Host = envOr("NOTIFIER_EMAIL_HOST", cfg.Email.Host)
	cfg.Email.Username = envOr("NOTIFIER_EMAIL_USERNAME", cfg.Email.Username)
	cfg.Email.Password = envOr("NOTIFIER_EMAIL_PASSWORD", cfg.Email.Password)
	cfg.Email.From = envOr("NOTIFIER_EMAIL_FROM", cfg.Email.From)
	if v := os.Getenv("NOTIFIER_EMAIL_PORT"); v != "" {
		port, err := strconv.Atoi(v)
		if err != nil {
			return Config{}, *webAddr, fmt.Errorf("invalid NOTIFIER_EMAIL_PORT: %w", err)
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

	return cfg, *webAddr, nil
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func reportConfigIssues(cfg *Config, pages []PageTarget, state *store) {
	for routeURL, route := range cfg.Routes {
		if len(route.Email) > 0 && cfg.Email.Host == "" {
			fmt.Printf("Warning: route %s has email recipients, but email is not configured\n", routeURL)
		}
		if len(route.Telegram) > 0 && cfg.Telegram.Token == "" {
			fmt.Printf("Warning: route %s has Telegram chats, but Telegram is not configured\n", routeURL)
		}
		if route.Script != "" {
			if err := state.scriptExists(route.Script); err != nil {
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
