package notifier

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/smtp"
	"strconv"
	"strings"
	"sync"
	"time"

	u "net/url"

	"github.com/PuerkitoBio/goquery"
	http "github.com/bogdanfinn/fhttp"
	tls_client "github.com/bogdanfinn/tls-client"
	"github.com/gen2brain/beeep"
)

func sendNotifications(ctx context.Context, client tls_client.HttpClient, cfg *Config, state *store, target *PageTarget, doc *goquery.Document, messages []string, newHash, newBody []byte) error {
	route, routeKey := cfg.routeFor(target.URL)
	if routeKey == "" {
		fmt.Printf("No route configured for %s; sending system notification only\n", target.URL)
	} else {
		fmt.Printf("Using route %q for %s (email: %d, telegram: %d)\n", routeKey, target.URL, len(route.Email), len(route.Telegram))
	}

	var icon []byte
	if route.System == nil || *route.System {
		icon = fetchFavicon(ctx, client, target.URL, doc)
		if len(icon) == 0 {
			icon = []byte{}
		}
	}

	var telegramTargets []string
	for _, chatID := range route.Telegram {
		if strings.Contains(chatID, ":") {
			fmt.Printf("Error sending Telegram message for %s: the telegram value looks like a bot token, not a chat ID; use a numeric chat ID or @channel username\n", target.URL)
			continue
		}
		telegramTargets = append(telegramTargets, chatID)
	}

	var jobs []PendingNotification
	for _, msg := range messages {
		if route.System == nil || *route.System {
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
		for _, chatID := range telegramTargets {
			jobs = append(jobs, PendingNotification{
				URL:     target.URL,
				Channel: channelTelegram,
				Target:  chatID,
				Message: msg,
			})
		}
	}

	if _, err := state.commitChange(target.URL, newHash, newBody, jobs); err != nil {
		return fmt.Errorf("save change: %w", err)
	}
	return nil
}

func retryPending(ctx context.Context, client tls_client.HttpClient, cfg *Config, state *store, pageURL string) {
	items, err := state.forURL(pageURL)
	if err != nil {
		fmt.Printf("Error loading pending notifications for %s: %v\n", pageURL, err)
		return
	}
	var wg sync.WaitGroup
	for _, item := range items {
		wg.Add(1)
		go func(item PendingNotification) {
			defer wg.Done()
			if err := sendPending(ctx, client, cfg, item); err != nil {
				fmt.Printf("Error sending %s notification for %s: %v (kept in pending for retry)\n", item.Channel, item.URL, err)
				return
			}
			if err := state.remove(item.ID); err != nil {
				fmt.Printf("Error removing sent %s notification for %s: %v\n", item.Channel, item.URL, err)
				return
			}
			switch item.Channel {
			case channelSystem:
				fmt.Printf("Queued system notification sent for %s\n", item.URL)
			case channelEmail:
				fmt.Printf("Queued email sent to %s for %s\n", item.Target, item.URL)
			case channelTelegram:
				fmt.Printf("Queued Telegram message sent to %s for %s\n", item.Target, item.URL)
			}
		}(item)
	}
	wg.Wait()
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
