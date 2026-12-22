package notifier

import (
	"database/sql"
)

var (
	maxPageSize      int64 = 1 << 60
	maxIconSize      int64 = 1 << 20
	defaultSelectors       = []string{"a", "p", "h1", "h2", "h3", "h4", "h5", "h6", "span", "li", "ul"}
)

const (
	databaseFile      = "notifier.db"
	legacyPagesFile   = "pages.csv"
	legacyPendingFile = "pending.json"

	defaultCheckIntervalSeconds    = 60
	defaultHostRequestDelaySeconds = 5
	defaultMaxConcurrentChecks     = 4
	defaultFetchAttempts           = 3

	channelSystem   = "system"
	channelEmail    = "email"
	channelTelegram = "telegram"
)

// PageTarget notification target page info
type PageTarget struct {
	URL         string
	Alg         string
	Selectors   []string
	Hash        []byte
	Body        []byte
	Content     []string
	Paused      bool
	LastChecked int64
	LastError   string
}

// Config holds notification channel settings and per-URL routing
type Config struct {
	Email    EmailConfig      `json:"email"`
	Telegram TelegramConfig   `json:"telegram"`
	Routes   map[string]Route `json:"routes"`
	Settings Settings         `json:"settings"`
}

type Settings struct {
	CheckIntervalSeconds    int `json:"check_interval_seconds"`
	HostRequestDelaySeconds int `json:"host_request_delay_seconds"`
	MaxConcurrentChecks     int `json:"max_concurrent_checks"`
	FetchAttempts           int `json:"fetch_attempts"`
}

func (s Settings) normalized() Settings {
	if s.CheckIntervalSeconds <= 0 {
		s.CheckIntervalSeconds = defaultCheckIntervalSeconds
	}
	if s.HostRequestDelaySeconds <= 0 {
		s.HostRequestDelaySeconds = defaultHostRequestDelaySeconds
	}
	if s.MaxConcurrentChecks <= 0 {
		s.MaxConcurrentChecks = defaultMaxConcurrentChecks
	}
	if s.FetchAttempts <= 0 {
		s.FetchAttempts = defaultFetchAttempts
	}
	return s
}

type EmailConfig struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Username string `json:"username"`
	Password string `json:"password"`
	From     string `json:"from"`
}

type TelegramConfig struct {
	Token string `json:"token"`
}

type Route struct {
	System   *bool    `json:"system"`
	Email    []string `json:"email"`
	Telegram []string `json:"telegram"`
	Script   string   `json:"script,omitempty"`
}

type PendingNotification struct {
	ID      int64  `json:"id"`
	URL     string `json:"url"`
	Channel string `json:"channel"`
	Target  string `json:"target,omitempty"`
	Message string `json:"message"`
	Icon    []byte `json:"icon,omitempty"`
}

type store struct {
	db *sql.DB
}
