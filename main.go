package main

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/tls"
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
	_ "github.com/sergeymakinen/go-ico"
)

var (
	maxPageSize int64 = 1 << 60
	maxIconSize int64 = 1 << 20
)

const hostRequestDelay = 5 * time.Second

// PageTarget notification target page info
type PageTarget struct {
	URL         string
	Alg         string
	Selectors   []string
	Hash        []byte
	PendingHash []byte
	Content     []string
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

func main() {
	cfg, err := loadConfig()
	if err != nil {
		log.Fatal(err)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	file, err := os.Open("pages.csv")
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	defer file.Close()

	r := csv.NewReader(file)
	hostTargets := make(map[string][]PageTarget)

	for i := 1; ; i++ {
		field, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			fmt.Printf("Line %d: CSV read error: %v\n", i, err)
			continue
		}

		if len(field) != 3 {
			fmt.Printf("Line %d: page entry must consist of 3 fields (URL, algorithm, base64 hash)\n", i)
			continue
		}

		parsedURL, err := u.ParseRequestURI(field[0])
		if err != nil {
			fmt.Printf("Line %d: invalid URL in first column: %v\n", i, err)
			continue
		}

		var hash []byte
		if field[2] != "" {
			hash, err = base64.RawStdEncoding.DecodeString(field[2])
		} else {
			hash = nil
		}
		if err != nil {
			fmt.Printf("Line %d: invalid base64 hash in third column: %v\n", i, err)
			continue
		}

		hostTargets[parsedURL.Host] = append(hostTargets[parsedURL.Host], PageTarget{
			URL:       parsedURL.String(),
			Alg:       field[1],
			Selectors: []string{"a", "p", "h1", "h2", "h3", "h4", "h5", "h6", "span", "li", "ul"},
			Hash:      hash,
		})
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
					checkPage(ctx, client, &cfg, &pages[idx])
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

	var pages []PageTarget
	for _, targets := range hostTargets {
		pages = append(pages, targets...)
	}
	save("pages.csv", pages)
}

// checkPage checks whether page has changed
func checkPage(ctx context.Context, client tls_client.HttpClient, cfg *Config, target *PageTarget) {
	req, err := newGetRequest(ctx, target.URL)
	if err != nil {
		fmt.Printf("Error creating request for %s: %v\n", target.URL, err)
		return
	}

	resp, err := client.Do(req)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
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
		// Require the new content to be stable across two checks before notifying.
		if target.Hash != nil && !bytes.Equal(target.PendingHash, newHash) {
			if hadContent {
				printContentDiff(target.URL, target.Content, lines)
			}
			target.PendingHash = newHash
			fmt.Printf("Content changed for %s; waiting for next check to confirm\n", target.URL)
			return
		}
		msg := fmt.Sprintf("URL %s has been updated!", target.URL)
		sendNotifications(ctx, client, cfg, target, doc, msg)
		target.Hash = newHash
		target.PendingHash = nil
		target.Content = lines
		fmt.Printf("(%x) URL %s has been updated!\n", newHash[:6], target.URL)
	} else {
		target.PendingHash = nil
	}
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
			fmt.Printf("Warning: route %s does not match any URL in pages.csv\n", routeURL)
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

func sendNotifications(ctx context.Context, client tls_client.HttpClient, cfg *Config, target *PageTarget, doc *goquery.Document, msg string) {
	route, routeKey := cfg.routeFor(target.URL)
	if routeKey == "" {
		fmt.Printf("No route configured for %s; sending system notification only\n", target.URL)
	} else {
		fmt.Printf("Using route %q for %s (email: %d, telegram: %d)\n", routeKey, target.URL, len(route.Email), len(route.Telegram))
	}

	if route.System == nil || *route.System {
		icon := fetchFavicon(ctx, client, target.URL, doc)
		if len(icon) == 0 {
			icon = []byte{}
		}
		if err := beeep.Notify(target.URL, msg, icon); err != nil {
			fmt.Printf("Error sending system notification for %s: %v\n", target.URL, err)
		} else {
			fmt.Printf("System notification sent for %s\n", target.URL)
		}
	}

	if len(route.Email) > 0 {
		subject := fmt.Sprintf("Page updated: %s", target.URL)
		for _, to := range route.Email {
			if err := sendEmail(cfg.Email, to, subject, msg); err != nil {
				fmt.Printf("Error sending email to %s for %s: %v\n", to, target.URL, err)
			} else {
				fmt.Printf("Email sent to %s for %s\n", to, target.URL)
			}
		}
	}

	if len(route.Telegram) > 0 {
		for _, chatID := range route.Telegram {
			if strings.Contains(chatID, ":") {
				fmt.Printf("Error sending Telegram message for %s: the telegram value looks like a bot token, not a chat ID; use a numeric chat ID or @channel username\n", target.URL)
				continue
			}
			if err := sendTelegram(ctx, client, cfg.Telegram.Token, chatID, msg); err != nil {
				fmt.Printf("Error sending Telegram message to %s for %s: %v\n", chatID, target.URL, err)
			} else {
				fmt.Printf("Telegram message sent to %s for %s\n", chatID, target.URL)
			}
		}
	}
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
		return err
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

// save saves pages to csv file
func save(path string, pages []PageTarget) error {
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	defer file.Close()

	w := csv.NewWriter(file)
	for _, page := range pages {
		url := page.URL
		alg := page.Alg
		hash := base64.RawStdEncoding.EncodeToString(page.Hash)
		w.Write([]string{url, alg, hash})
	}
	w.Flush()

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
