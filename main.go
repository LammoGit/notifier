package main

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/csv"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"log"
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

// PageTarget notification target page info
type PageTarget struct {
	URL       string
	Alg       string
	Selectors []string
	Hash      []byte
}

func main() {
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

	var wg sync.WaitGroup

	jar := tls_client.NewCookieJar()
	options := []tls_client.HttpClientOption{
		tls_client.WithTimeoutSeconds(30),
		tls_client.WithClientProfile(profiles.Chrome_150),
		tls_client.WithNotFollowRedirects(),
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
					checkPage(ctx, client, &pages[idx])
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
func checkPage(ctx context.Context, client tls_client.HttpClient, target *PageTarget) {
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

	content := []byte(extracted.String())
	if len(content) == 0 {
		fmt.Printf("Warning: selectors %v matched nothing on %s\n", selectors, target.URL)
		return
	}

	newHash, err := hash(content, target.Alg)
	if err != nil {
		fmt.Printf("Error hashing %s: %v\n", target.URL, err)
		return
	}

	if target.Hash == nil || !bytes.Equal(target.Hash, newHash) {
		msg := fmt.Sprintf("URL %s has been updated!", target.URL)
		icon := fetchFavicon(ctx, client, target.URL, doc)
		if len(icon) == 0 {
			icon = []byte{}
		}
		beeep.Notify(target.URL, msg, icon)
		target.Hash = newHash
		fmt.Printf("(%x) URL %s has been updated!\n", newHash[:6], target.URL)
	}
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
