package notifier

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"

	u "net/url"

	"github.com/PuerkitoBio/goquery"
	http "github.com/bogdanfinn/fhttp"
	tls_client "github.com/bogdanfinn/tls-client"
)

type contentCache struct {
	mu      sync.Mutex
	entries map[string][]string
}

func newContentCache() *contentCache {
	return &contentCache{entries: make(map[string][]string)}
}

func (c *contentCache) get(pageURL string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.entries[pageURL]
}

func (c *contentCache) set(pageURL string, lines []string) {
	if lines == nil {
		return
	}
	c.mu.Lock()
	c.entries[pageURL] = lines
	c.mu.Unlock()
}

type checkController struct {
	mu       sync.Mutex
	active   map[string]int
	urlLocks map[string]*sync.Mutex
	requests chan []string
}

func newCheckController() *checkController {
	return &checkController{
		active:   make(map[string]int),
		urlLocks: make(map[string]*sync.Mutex),
		requests: make(chan []string, 128),
	}
}

func (c *checkController) begin(pageURL string) {
	c.mu.Lock()
	c.active[pageURL]++
	c.mu.Unlock()
}

func (c *checkController) end(pageURL string) {
	c.mu.Lock()
	if c.active[pageURL] <= 1 {
		delete(c.active, pageURL)
	} else {
		c.active[pageURL]--
	}
	c.mu.Unlock()
}

func (c *checkController) updating(pageURL string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.active[pageURL] > 0
}

func (c *checkController) urlLock(pageURL string) *sync.Mutex {
	c.mu.Lock()
	defer c.mu.Unlock()
	lock, ok := c.urlLocks[pageURL]
	if !ok {
		lock = &sync.Mutex{}
		c.urlLocks[pageURL] = lock
	}
	return lock
}

func (c *checkController) enqueue(urls []string) bool {
	if len(urls) == 0 {
		return false
	}
	select {
	case c.requests <- append([]string(nil), urls...):
		return true
	default:
		return false
	}
}

func runChecker(ctx context.Context, client tls_client.HttpClient, cfgMgr *configManager, state *store, ctrl *checkController) {
	cache := newContentCache()
	go runManualChecks(ctx, client, cfgMgr, state, cache, ctrl)
	for {
		cfg := cfgMgr.get()
		pages, err := state.pages()
		if err != nil {
			fmt.Printf("Error loading pages: %v\n", err)
		} else if len(pages) > 0 {
			checkPages(ctx, client, cfg, state, pages, cache, ctrl, false)
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Duration(cfg.Settings.CheckIntervalSeconds) * time.Second):
		}
	}
}

func runManualChecks(ctx context.Context, client tls_client.HttpClient, cfgMgr *configManager, state *store, cache *contentCache, ctrl *checkController) {
	for {
		select {
		case <-ctx.Done():
			return
		case urls := <-ctrl.requests:
			go func(urls []string) {
				cfg := cfgMgr.get()
				pages, err := state.pages()
				if err != nil {
					fmt.Printf("Error loading pages: %v\n", err)
					return
				}
				wanted := make(map[string]bool, len(urls))
				for _, pageURL := range urls {
					wanted[pageURL] = true
				}
				var selected []PageTarget
				for _, page := range pages {
					if wanted[page.URL] {
						selected = append(selected, page)
					}
				}
				if len(selected) == 0 {
					return
				}
				checkPages(ctx, client, cfg, state, selected, cache, ctrl, true)
			}(urls)
		}
	}
}

func checkPages(ctx context.Context, client tls_client.HttpClient, cfg Config, state *store, pages []PageTarget, cache *contentCache, ctrl *checkController, allowPaused bool) {
	hostTargets := make(map[string][]PageTarget)
	for _, target := range pages {
		if !allowPaused && (target.Paused || isPagePaused(state, target.URL)) {
			continue
		}
		parsedURL, err := u.ParseRequestURI(target.URL)
		if err != nil {
			fmt.Printf("Skipping invalid URL %q in database: %v\n", target.URL, err)
			continue
		}
		target.Selectors = defaultSelectors
		target.Content = cache.get(target.URL)
		hostTargets[parsedURL.Host] = append(hostTargets[parsedURL.Host], target)
	}

	settings := cfg.Settings.normalized()
	cfg.Settings = settings
	sem := make(chan struct{}, settings.MaxConcurrentChecks)

	var wg sync.WaitGroup
	for _, targets := range hostTargets {
		wg.Add(1)
		go func(pages []PageTarget) {
			defer wg.Done()

			for idx := range pages {
				if idx > 0 {
					select {
					case <-ctx.Done():
						return
					case <-time.After(time.Duration(settings.HostRequestDelaySeconds) * time.Second):
					}
				}
				if !allowPaused && isPagePaused(state, pages[idx].URL) {
					continue
				}
				select {
				case <-ctx.Done():
					return
				case sem <- struct{}{}:
				}
				lock := ctrl.urlLock(pages[idx].URL)
				lock.Lock()
				if !allowPaused && isPagePaused(state, pages[idx].URL) {
					lock.Unlock()
					<-sem
					continue
				}
				ctrl.begin(pages[idx].URL)
				checkPage(ctx, client, &cfg, state, &pages[idx], allowPaused)
				cache.set(pages[idx].URL, pages[idx].Content)
				ctrl.end(pages[idx].URL)
				lock.Unlock()
				<-sem
				if ctx.Err() == nil && (allowPaused || !isPagePaused(state, pages[idx].URL)) {
					retryPending(ctx, client, &cfg, state, pages[idx].URL)
				}
			}
		}(targets)
	}
	wg.Wait()
}

// checkPage checks whether page has changed
func checkPage(ctx context.Context, client tls_client.HttpClient, cfg *Config, state *store, target *PageTarget, allowPaused bool) {
	if !allowPaused && isPagePaused(state, target.URL) {
		return
	}
	fail := func(display, stored string) {
		fmt.Println(display)
		if err := state.setPageError(target.URL, stored); err != nil {
			fmt.Printf("Error saving error state for %s: %v\n", target.URL, err)
		}
	}
	resp, err := fetchPage(ctx, client, target.URL, cfg.Settings.FetchAttempts)
	if err != nil {
		if !errors.Is(err, context.Canceled) && ctx.Err() == nil {
			fail(fmt.Sprintf("Error fetching %s: %v", target.URL, err), fmt.Sprintf("fetch: %v", err))
		}
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		fail(fmt.Sprintf("Unexpected status for %s: %d", target.URL, resp.StatusCode), fmt.Sprintf("HTTP %d", resp.StatusCode))
		return
	}

	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxPageSize))
	if err != nil {
		if ctx.Err() == nil {
			fail(fmt.Sprintf("Error reading response body for %s: %v", target.URL, err), fmt.Sprintf("read response: %v", err))
		}
		return
	}
	if !allowPaused && isPagePaused(state, target.URL) {
		return
	}

	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(bodyBytes))
	if err != nil {
		fail(fmt.Sprintf("Error parsing HTML for %s: %v", target.URL, err), fmt.Sprintf("parse HTML: %v", err))
		return
	}

	selectors := target.Selectors
	if len(selectors) == 0 {
		selectors = []string{"body"}
	}

	lines := extractContentLines(doc, selectors)
	content := []byte(strings.Join(lines, "\n"))
	if len(content) == 0 {
		fail(fmt.Sprintf("Warning: selectors %v matched nothing on %s", selectors, target.URL), "selectors matched nothing")
		return
	}

	newHash, err := hash(content, target.Alg)
	if err != nil {
		fail(fmt.Sprintf("Error hashing %s: %v", target.URL, err), fmt.Sprintf("hash: %v", err))
		return
	}

	// First check (or an older database row without a stored body): store the
	// current content as the baseline so filters have a previous body to compare
	// against on later checks.
	if target.Hash == nil || len(target.Body) == 0 {
		if _, err := state.commitChange(target.URL, newHash, bodyBytes, nil); err != nil {
			fail(fmt.Sprintf("Error storing baseline for %s: %v", target.URL, err), fmt.Sprintf("save baseline: %v", err))
			return
		}
		target.Hash = newHash
		target.Body = bodyBytes
		target.Content = lines
		fmt.Printf("Stored baseline for %s\n", target.URL)
		return
	}

	if !bytes.Equal(target.Hash, newHash) {
		oldLines := target.Content
		if oldLines == nil && len(target.Body) > 0 {
			if oldDoc, err := goquery.NewDocumentFromReader(bytes.NewReader(target.Body)); err == nil {
				oldLines = extractContentLines(oldDoc, selectors)
			}
		}
		route, _ := cfg.routeFor(target.URL)
		decision := notificationDecision{Notify: true}
		if route.Script != "" {
			input := map[string]any{
				"url":          target.URL,
				"title":        strings.TrimSpace(doc.Find("title").First().Text()),
				"alg":          target.Alg,
				"previousHash": hex.EncodeToString(target.Hash),
				"hash":         hex.EncodeToString(newHash),
				"previousBody": string(target.Body),
				"currentBody":  string(bodyBytes),
			}
			decision, err = runNotificationScript(state, route.Script, input, target.Body, bodyBytes)
			if err != nil {
				fmt.Printf("Error running script %s for %s: %v (notifying anyway)\n", route.Script, target.URL, err)
				decision = notificationDecision{Notify: true}
			}
		}

		if !decision.Notify {
			if _, err := state.commitChange(target.URL, newHash, bodyBytes, nil); err != nil {
				fail(fmt.Sprintf("Error saving suppressed change for %s: %v", target.URL, err), fmt.Sprintf("save change: %v", err))
				return
			}
			target.Hash = newHash
			target.Body = bodyBytes
			target.Content = lines
			fmt.Printf("Script %s suppressed notification for %s\n", route.Script, target.URL)
			return
		}

		if oldLines != nil {
			printContentDiff(target.URL, oldLines, lines)
		}
		msg := fmt.Sprintf("URL %s has been updated!", target.URL)
		messages := decision.notificationMessages(msg)
		if err := sendNotifications(ctx, client, cfg, state, target, doc, messages, newHash, bodyBytes); err != nil {
			fail(fmt.Sprintf("Error queueing notifications for %s: %v", target.URL, err), fmt.Sprintf("save change: %v", err))
			return
		}
		target.Hash = newHash
		target.Body = bodyBytes
		target.Content = lines
		fmt.Printf("(%x) URL %s has been updated!\n", newHash[:6], target.URL)
		return
	}

	if !bytes.Equal(target.Body, bodyBytes) {
		if err := state.updateBody(target.URL, bodyBytes); err != nil {
			fail(fmt.Sprintf("Error saving response body for %s: %v", target.URL, err), fmt.Sprintf("save body: %v", err))
			return
		}
		target.Body = bodyBytes
		target.Content = lines
		return
	}
	if err := state.markChecked(target.URL); err != nil {
		fail(fmt.Sprintf("Error updating last check time for %s: %v", target.URL, err), fmt.Sprintf("save check time: %v", err))
	}
	target.Content = lines
}

func extractContentLines(doc *goquery.Document, selectors []string) []string {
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
	return lines
}

// fetchPage fetches a URL, retrying transient network and server errors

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

// loadConfig loads stored config, then applies environment and flag overrides
