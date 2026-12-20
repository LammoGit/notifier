package main

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/tls"
	"database/sql"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/png"
	"io"
	"log"
	"net"
	"net/smtp"
	"sort"
	"strconv"
	"strings"

	u "net/url"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/PuerkitoBio/goquery"
	http "github.com/bogdanfinn/fhttp"
	tls_client "github.com/bogdanfinn/tls-client"
	"github.com/bogdanfinn/tls-client/profiles"
	"github.com/gen2brain/beeep"
	_ "github.com/mattn/go-sqlite3"
	_ "github.com/sergeymakinen/go-ico"
)

var (
	maxPageSize      int64 = 1 << 60
	maxIconSize      int64 = 1 << 20
	defaultSelectors       = []string{"a", "p", "h1", "h2", "h3", "h4", "h5", "h6", "span", "li", "ul"}
)

const (
	hostRequestDelay    = 5 * time.Second
	databaseFile        = "notifier.db"
	legacyPagesFile     = "pages.csv"
	legacyPendingFile   = "pending.json"
	fetchAttempts       = 3
	maxConcurrentChecks = 4

	channelSystem   = "system"
	channelEmail    = "email"
	channelTelegram = "telegram"
)

// PageTarget notification target page info
type PageTarget struct {
	URL       string
	Alg       string
	Selectors []string
	Hash      []byte
	Content   []string
}

// Config holds notification channel settings and per-URL routing
type Config struct {
	Email    EmailConfig      `json:"email"`
	Telegram TelegramConfig   `json:"telegram"`
	Routes   map[string]Route `json:"routes"`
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

func main() {
	cfg, err := loadConfig()
	if err != nil {
		log.Fatal(err)
	}

	state, err := openStore(databaseFile)
	if err != nil {
		log.Fatal(err)
	}
	defer state.close()

	pendingCount, err := state.pendingCount()
	if err != nil {
		log.Fatal(err)
	}
	pageCount, err := state.pageCount()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("Loaded %d pages and %d pending notifications\n", pageCount, pendingCount)

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	pages, err := state.pages()
	if err != nil {
		log.Fatal(err)
	}

	hostTargets := make(map[string][]PageTarget)
	for _, target := range pages {
		parsedURL, err := u.ParseRequestURI(target.URL)
		if err != nil {
			fmt.Printf("Skipping invalid URL %q in database: %v\n", target.URL, err)
			continue
		}
		target.Selectors = defaultSelectors
		hostTargets[parsedURL.Host] = append(hostTargets[parsedURL.Host], target)
	}
	if len(pages) == 0 {
		fmt.Println("No pages configured in notifier.db")
	}

	reportConfigIssues(&cfg, hostTargets)

	var wg sync.WaitGroup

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

	sem := make(chan struct{}, maxConcurrentChecks)
	for _, targets := range hostTargets {
		wg.Add(1)
		go func(pages []PageTarget) {
			defer wg.Done()

			for {
				for idx := range pages {
					if idx > 0 {
						select {
						case <-ctx.Done():
							return
						case <-time.After(hostRequestDelay):
						}
					}
					select {
					case <-ctx.Done():
						return
					case sem <- struct{}{}:
					}
					checkPage(ctx, client, &cfg, state, &pages[idx])
					<-sem
				}

				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Minute):
				}
			}
		}(targets)
	}

	<-ctx.Done()
	fmt.Println("\nShutting down gracefully...")
	wg.Wait()
}

// checkPage checks whether page has changed
func checkPage(ctx context.Context, client tls_client.HttpClient, cfg *Config, state *store, target *PageTarget) {
	retryPending(ctx, client, cfg, state, target.URL)

	resp, err := fetchPage(ctx, client, target.URL)
	if err != nil {
		if !errors.Is(err, context.Canceled) && ctx.Err() == nil {
			fmt.Printf("Error fetching %s: %v\n", target.URL, err)
		}
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		fmt.Printf("Unexpected status for %s: %d\n", target.URL, resp.StatusCode)
		return
	}

	doc, err := goquery.NewDocumentFromReader(io.LimitReader(resp.Body, maxPageSize))
	if err != nil {
		fmt.Printf("Error parsing HTML for %s: %v\n", target.URL, err)
		return
	}

	selectors := target.Selectors
	if len(selectors) == 0 {
		selectors = []string{"body"}
	}

	var extracted strings.Builder
	for _, sel := range selectors {
		doc.Find(sel).Each(func(i int, s *goquery.Selection) {
			text := strings.TrimSpace(s.Text())
			if text != "" {
				extracted.WriteString(sel)
				extracted.WriteString(": ")
				extracted.WriteString(text)
				extracted.WriteString("\n")
			}
		})
	}

	lines := strings.Split(extracted.String(), "\n")
	sort.Strings(lines)
	content := []byte(strings.Join(lines, "\n"))
	if len(content) == 0 {
		fmt.Printf("Warning: selectors %v matched nothing on %s\n", selectors, target.URL)
		return
	}

	newHash, err := hash(content, target.Alg)
	if err != nil {
		fmt.Printf("Error hashing %s: %v\n", target.URL, err)
		return
	}

	hadContent := target.Content != nil
	if !hadContent {
		target.Content = lines
	}

	if target.Hash == nil || !bytes.Equal(target.Hash, newHash) {
		if hadContent {
			printContentDiff(target.URL, target.Content, lines)
		}
		msg := fmt.Sprintf("URL %s has been updated!", target.URL)
		if err := sendNotifications(ctx, client, cfg, state, target, doc, msg, newHash); err != nil {
			fmt.Printf("Error queueing notifications for %s: %v\n", target.URL, err)
			return
		}
		target.Hash = newHash
		target.Content = lines
		fmt.Printf("(%x) URL %s has been updated!\n", newHash[:6], target.URL)
	}
}

// fetchPage fetches a URL, retrying transient network and server errors
func fetchPage(ctx context.Context, client tls_client.HttpClient, pageURL string) (*http.Response, error) {
	var lastErr error
	for attempt := 1; attempt <= fetchAttempts; attempt++ {
		req, err := newGetRequest(ctx, pageURL)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		if err == nil && (resp.StatusCode < 500 || attempt == fetchAttempts) {
			return resp, nil
		}
		if err == nil {
			resp.Body.Close()
			lastErr = fmt.Errorf("unexpected status %d", resp.StatusCode)
		} else {
			lastErr = err
		}
		if ctx.Err() != nil || attempt == fetchAttempts {
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Duration(attempt) * 2 * time.Second):
		}
	}
	return nil, lastErr
}

// printContentDiff prints a limited summary of added and removed lines
func printContentDiff(pageURL string, oldLines, newLines []string) {
	oldCounts := make(map[string]int, len(oldLines))
	for _, line := range oldLines {
		oldCounts[line]++
	}
	newCounts := make(map[string]int, len(newLines))
	for _, line := range newLines {
		newCounts[line]++
	}

	var added, removed []string
	for line, count := range newCounts {
		for i := count - oldCounts[line]; i > 0; i-- {
			added = append(added, line)
		}
	}
	for line, count := range oldCounts {
		for i := count - newCounts[line]; i > 0; i-- {
			removed = append(removed, line)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)

	const maxLines = 10
	fmt.Printf("Changes for %s:\n", pageURL)
	for i, line := range removed {
		if i >= maxLines {
			fmt.Printf("  ... and %d more removed lines\n", len(removed)-maxLines)
			break
		}
		fmt.Printf("  - %.300s\n", line)
	}
	for i, line := range added {
		if i >= maxLines {
			fmt.Printf("  ... and %d more added lines\n", len(added)-maxLines)
			break
		}
		fmt.Printf("  + %.300s\n", line)
	}
}

// loadConfig loads config.json, then applies environment and flag overrides
func loadConfig() (Config, error) {
	var cfg Config

	configPath := flag.String("config", "config.json", "path to JSON config file")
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
			return cfg, fmt.Errorf("parse %s: %w", *configPath, err)
		}
		fmt.Printf("Loaded config from %s\n", *configPath)
	} else if configExplicit || !errors.Is(err, os.ErrNotExist) {
		return cfg, fmt.Errorf("read %s: %w", *configPath, err)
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
			return cfg, fmt.Errorf("invalid NOTIFIER_EMAIL_PORT: %w", err)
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

	fmt.Printf("Email configured: %t, Telegram configured: %t, routes: %d\n", cfg.Email.Host != "", cfg.Telegram.Token != "", len(cfg.Routes))

	return cfg, nil
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func reportConfigIssues(cfg *Config, hostTargets map[string][]PageTarget) {
	for routeURL, route := range cfg.Routes {
		if len(route.Email) > 0 && cfg.Email.Host == "" {
			fmt.Printf("Warning: route %s has email recipients, but email is not configured\n", routeURL)
		}
		if len(route.Telegram) > 0 && cfg.Telegram.Token == "" {
			fmt.Printf("Warning: route %s has Telegram chats, but Telegram is not configured\n", routeURL)
		}
		if routeURL == "*" {
			continue
		}
		found := false
		for _, targets := range hostTargets {
			for _, target := range targets {
				if target.URL == routeURL {
					found = true
					break
				}
			}
			if found {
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

func sendNotifications(ctx context.Context, client tls_client.HttpClient, cfg *Config, state *store, target *PageTarget, doc *goquery.Document, msg string, newHash []byte) error {
	route, routeKey := cfg.routeFor(target.URL)
	if routeKey == "" {
		fmt.Printf("No route configured for %s; sending system notification only\n", target.URL)
	} else {
		fmt.Printf("Using route %q for %s (email: %d, telegram: %d)\n", routeKey, target.URL, len(route.Email), len(route.Telegram))
	}

	var jobs []PendingNotification
	if route.System == nil || *route.System {
		icon := fetchFavicon(ctx, client, target.URL, doc)
		if len(icon) == 0 {
			icon = []byte{}
		}
		jobs = append(jobs, PendingNotification{
			URL:     target.URL,
			Channel: channelSystem,
			Message: msg,
			Icon:    icon,
		})
	}

	for _, to := range route.Email {
		jobs = append(jobs, PendingNotification{
			URL:     target.URL,
			Channel: channelEmail,
			Target:  to,
			Message: msg,
		})
	}

	for _, chatID := range route.Telegram {
		if strings.Contains(chatID, ":") {
			fmt.Printf("Error sending Telegram message for %s: the telegram value looks like a bot token, not a chat ID; use a numeric chat ID or @channel username\n", target.URL)
			continue
		}
		jobs = append(jobs, PendingNotification{
			URL:     target.URL,
			Channel: channelTelegram,
			Target:  chatID,
			Message: msg,
		})
	}

	stored, err := state.commitChange(target.URL, newHash, jobs)
	if err != nil {
		return fmt.Errorf("save change: %w", err)
	}

	for _, item := range stored {
		if err := sendPending(ctx, client, cfg, item); err != nil {
			fmt.Printf("Error sending %s notification for %s: %v (kept in pending for retry)\n", item.Channel, target.URL, err)
			continue
		}
		if err := state.remove(item.ID); err != nil {
			fmt.Printf("Error removing sent %s notification for %s: %v\n", item.Channel, target.URL, err)
			continue
		}
		switch item.Channel {
		case channelSystem:
			fmt.Printf("System notification sent for %s\n", target.URL)
		case channelEmail:
			fmt.Printf("Email sent to %s for %s\n", item.Target, target.URL)
		case channelTelegram:
			fmt.Printf("Telegram message sent to %s for %s\n", item.Target, target.URL)
		}
	}
	return nil
}

func retryPending(ctx context.Context, client tls_client.HttpClient, cfg *Config, state *store, pageURL string) {
	items, err := state.forURL(pageURL)
	if err != nil {
		fmt.Printf("Error loading pending notifications for %s: %v\n", pageURL, err)
		return
	}
	for _, item := range items {
		if err := sendPending(ctx, client, cfg, item); err != nil {
			fmt.Printf("Error retrying %s notification for %s: %v\n", item.Channel, item.URL, err)
			continue
		}
		if err := state.remove(item.ID); err != nil {
			fmt.Printf("Error removing retried %s notification for %s: %v\n", item.Channel, item.URL, err)
			continue
		}
		fmt.Printf("Retried %s notification for %s successfully\n", item.Channel, item.URL)
	}
}

func sendPending(ctx context.Context, client tls_client.HttpClient, cfg *Config, item PendingNotification) error {
	switch item.Channel {
	case channelSystem:
		icon := item.Icon
		if icon == nil {
			icon = []byte{}
		}
		return beeep.Notify(item.URL, item.Message, icon)
	case channelEmail:
		subject := fmt.Sprintf("Page updated: %s", item.URL)
		return sendEmail(cfg.Email, item.Target, subject, item.Message)
	case channelTelegram:
		return sendTelegram(ctx, client, cfg.Telegram.Token, item.Target, item.Message)
	default:
		return fmt.Errorf("unknown notification channel %q", item.Channel)
	}
}

func openStore(path string) (*store, error) {
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)

	s := &store{db: db}
	if err := s.init(); err != nil {
		db.Close()
		return nil, err
	}
	if err := s.importLegacyPages(legacyPagesFile); err != nil {
		db.Close()
		return nil, err
	}
	if err := s.importLegacyPending(legacyPendingFile); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *store) init() error {
	stmts := []string{
		`PRAGMA busy_timeout = 5000`,
		`CREATE TABLE IF NOT EXISTS pages (
			url TEXT PRIMARY KEY,
			alg TEXT NOT NULL,
			hash BLOB
		)`,
		`CREATE TABLE IF NOT EXISTS pending (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			url TEXT NOT NULL,
			channel TEXT NOT NULL,
			target TEXT NOT NULL DEFAULT '',
			message TEXT NOT NULL,
			icon BLOB
		)`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}

func (s *store) close() error { return s.db.Close() }

func (s *store) pendingCount() (int, error) {
	var count int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM pending`).Scan(&count)
	return count, err
}

func (s *store) pageCount() (int, error) {
	var count int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM pages`).Scan(&count)
	return count, err
}

func (s *store) pages() ([]PageTarget, error) {
	rows, err := s.db.Query(`SELECT url, alg, hash FROM pages ORDER BY rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var pages []PageTarget
	for rows.Next() {
		var page PageTarget
		if err := rows.Scan(&page.URL, &page.Alg, &page.Hash); err != nil {
			return nil, err
		}
		pages = append(pages, page)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return pages, nil
}

func (s *store) commitChange(pageURL string, newHash []byte, items []PendingNotification) ([]PendingNotification, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	res, err := tx.Exec(`UPDATE pages SET hash = ? WHERE url = ?`, newHash, pageURL)
	if err != nil {
		return nil, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if affected == 0 {
		return nil, fmt.Errorf("page %s not found in database", pageURL)
	}

	stored := make([]PendingNotification, 0, len(items))
	for _, item := range items {
		res, err := tx.Exec(
			`INSERT INTO pending (url, channel, target, message, icon) VALUES (?, ?, ?, ?, ?)`,
			item.URL, item.Channel, item.Target, item.Message, item.Icon,
		)
		if err != nil {
			return nil, err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return nil, err
		}
		item.ID = id
		stored = append(stored, item)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return stored, nil
}

func (s *store) remove(id int64) error {
	_, err := s.db.Exec(`DELETE FROM pending WHERE id = ?`, id)
	return err
}

func (s *store) forURL(pageURL string) ([]PendingNotification, error) {
	rows, err := s.db.Query(
		`SELECT id, url, channel, target, message, icon FROM pending WHERE url = ? ORDER BY id`,
		pageURL,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []PendingNotification
	for rows.Next() {
		var item PendingNotification
		if err := rows.Scan(&item.ID, &item.URL, &item.Channel, &item.Target, &item.Message, &item.Icon); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return items, nil
}

func (s *store) importLegacyPages(path string) error {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}
	defer file.Close()

	type legacyPage struct {
		url  string
		alg  string
		hash []byte
	}
	var pages []legacyPage
	index := make(map[string]int)

	r := csv.NewReader(file)
	for line := 1; ; line++ {
		field, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read %s line %d: %w", path, line, err)
		}
		if len(field) != 3 {
			return fmt.Errorf("%s line %d: expected 3 fields (URL, algorithm, base64 hash)", path, line)
		}

		parsedURL, err := u.ParseRequestURI(field[0])
		if err != nil {
			return fmt.Errorf("%s line %d: invalid URL: %w", path, line, err)
		}

		var pageHash []byte
		if field[2] != "" {
			pageHash, err = base64.RawStdEncoding.DecodeString(field[2])
			if err != nil {
				return fmt.Errorf("%s line %d: invalid base64 hash: %w", path, line, err)
			}
		}

		page := legacyPage{url: parsedURL.String(), alg: field[1], hash: pageHash}
		if i, ok := index[page.url]; ok {
			pages[i] = page
		} else {
			index[page.url] = len(pages)
			pages = append(pages, page)
		}
	}
	if len(pages) == 0 {
		return nil
	}

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	inserted := 0
	for _, page := range pages {
		res, err := tx.Exec(
			`INSERT OR IGNORE INTO pages (url, alg, hash) VALUES (?, ?, ?)`,
			page.url, page.alg, page.hash,
		)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err == nil {
			inserted += int(n)
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		fmt.Printf("Warning: could not remove migrated %s: %v\n", path, err)
	}
	fmt.Printf("Migrated %d new pages from %s to %s\n", inserted, path, databaseFile)
	return nil
}

func (s *store) importLegacyPending(path string) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}

	var items []PendingNotification
	if err := json.Unmarshal(data, &items); err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	if len(items) == 0 {
		return nil
	}

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, item := range items {
		if _, err := tx.Exec(
			`INSERT INTO pending (url, channel, target, message, icon) VALUES (?, ?, ?, ?, ?)`,
			item.URL, item.Channel, item.Target, item.Message, item.Icon,
		); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		fmt.Printf("Warning: could not remove migrated %s: %v\n", path, err)
	}
	fmt.Printf("Migrated %d pending notifications from %s to %s\n", len(items), path, databaseFile)
	return nil
}

func sendEmail(cfg EmailConfig, to, subject, body string) error {
	if cfg.Host == "" {
		return errors.New("SMTP host is not configured")
	}
	from := cfg.From
	if from == "" {
		from = cfg.Username
	}
	if from == "" {
		return errors.New("email sender is not configured")
	}
	port := cfg.Port
	if port == 0 {
		port = 587
	}

	conn, err := net.DialTimeout("tcp", net.JoinHostPort(cfg.Host, strconv.Itoa(port)), 15*time.Second)
	if err != nil {
		return fmt.Errorf("connect to SMTP %s:%d: %w", cfg.Host, port, err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(30 * time.Second))

	if port == 465 {
		tlsConn := tls.Client(conn, &tls.Config{ServerName: cfg.Host, MinVersion: tls.VersionTLS12})
		if err := tlsConn.Handshake(); err != nil {
			return fmt.Errorf("TLS handshake with SMTP %s:%d: %w", cfg.Host, port, err)
		}
		conn = tlsConn
	}

	c, err := smtp.NewClient(conn, cfg.Host)
	if err != nil {
		return fmt.Errorf("SMTP handshake with %s:%d: %w", cfg.Host, port, err)
	}
	defer c.Close()

	if port != 465 {
		if ok, _ := c.Extension("STARTTLS"); ok {
			if err := c.StartTLS(&tls.Config{ServerName: cfg.Host, MinVersion: tls.VersionTLS12}); err != nil {
				return fmt.Errorf("STARTTLS with SMTP %s:%d: %w", cfg.Host, port, err)
			}
		}
	}
	if cfg.Username != "" || cfg.Password != "" {
		if err := c.Auth(smtp.PlainAuth("", cfg.Username, cfg.Password, cfg.Host)); err != nil {
			return fmt.Errorf("SMTP auth for %s:%d: %w", cfg.Host, port, err)
		}
	}
	if err := c.Mail(from); err != nil {
		return fmt.Errorf("SMTP MAIL FROM %s via %s:%d: %w", from, cfg.Host, port, err)
	}
	if err := c.Rcpt(to); err != nil {
		return fmt.Errorf("SMTP RCPT TO %s via %s:%d: %w", to, cfg.Host, port, err)
	}

	w, err := c.Data()
	if err != nil {
		return fmt.Errorf("SMTP DATA via %s:%d: %w", cfg.Host, port, err)
	}
	msg := fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n%s\r\n", from, to, subject, body)
	if _, err := w.Write([]byte(msg)); err != nil {
		return fmt.Errorf("SMTP message body via %s:%d: %w", cfg.Host, port, err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("SMTP message end via %s:%d: %w", cfg.Host, port, err)
	}
	if err := c.Quit(); err != nil {
		return fmt.Errorf("SMTP QUIT via %s:%d: %w", cfg.Host, port, err)
	}
	return nil
}

func sendTelegram(ctx context.Context, client tls_client.HttpClient, token, chatID, text string) error {
	if token == "" {
		return errors.New("Telegram bot token is not configured")
	}

	form := u.Values{}
	form.Set("chat_id", chatID)
	form.Set("text", text)

	apiURL := "https://api.telegram.org/bot" + token + "/sendMessage"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header = http.Header{
		"content-type":      {"application/x-www-form-urlencoded"},
		http.HeaderOrderKey: {"content-type"},
	}

	resp, err := client.Do(req)
	if err != nil {
		var urlErr *u.Error
		if errors.As(err, &urlErr) {
			return fmt.Errorf("Telegram request failed: %w", urlErr.Err)
		}
		return fmt.Errorf("Telegram request failed: %s", strings.ReplaceAll(err.Error(), token, "<redacted>"))
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("Telegram API returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

// newGetRequest creates a GET request with browser-like headers
func newGetRequest(ctx context.Context, rawURL string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header = http.Header{
		"accept":          {"*/*"},
		"accept-language": {"de-DE,de;q=0.9,en-US;q=0.8,en;q=0.7"},
		"user-agent":      {"Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/150.0.0.0 Safari/537.36"},
		http.HeaderOrderKey: {
			"accept",
			"accept-language",
			"user-agent",
		},
	}
	return req, nil
}

// fetchFavicon returns the site's favicon as PNG data, or nil if unavailable
func fetchFavicon(ctx context.Context, client tls_client.HttpClient, pageURL string, doc *goquery.Document) []byte {
	base, err := u.Parse(pageURL)
	if err != nil {
		return nil
	}

	var iconURLs []string
	if doc != nil {
		doc.Find("link[rel][href]").Each(func(_ int, s *goquery.Selection) {
			rel, _ := s.Attr("rel")
			if !strings.Contains(strings.ToLower(rel), "icon") {
				return
			}
			href, _ := s.Attr("href")
			ref, err := u.Parse(strings.TrimSpace(href))
			if err != nil {
				return
			}
			iconURLs = append(iconURLs, base.ResolveReference(ref).String())
		})
	}
	if base.Scheme != "" && base.Host != "" {
		iconURLs = append(iconURLs, (&u.URL{Scheme: base.Scheme, Host: base.Host, Path: "/favicon.ico"}).String())
	}

	for _, iconURL := range iconURLs {
		req, err := newGetRequest(ctx, iconURL)
		if err != nil {
			continue
		}
		resp, err := client.Do(req)
		if err != nil {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, maxIconSize))
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK {
			continue
		}
		img, _, err := image.Decode(bytes.NewReader(data))
		if err != nil {
			continue
		}
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			continue
		}
		return buf.Bytes()
	}
	return nil
}

// hash returns hash of buffer contents using specified algorithm
func hash(buf []byte, alg string) ([]byte, error) {
	switch alg {
	case "sha1":
		hash := sha1.Sum(buf)
		return hash[:], nil
	case "sha256":
		hash := sha256.Sum256(buf)
		return hash[:], nil
	case "md5":
		hash := md5.Sum(buf)
		return hash[:], nil
	default:
		return nil, fmt.Errorf("unsupported hashing algorithm: %s", alg)
	}
}
