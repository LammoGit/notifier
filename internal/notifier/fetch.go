package notifier

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"fmt"
	"image"
	"image/png"
	"io"
	"strings"
	"time"

	u "net/url"

	"github.com/PuerkitoBio/goquery"
	http "github.com/bogdanfinn/fhttp"
	tls_client "github.com/bogdanfinn/tls-client"
	_ "github.com/sergeymakinen/go-ico"
)

func fetchPage(ctx context.Context, client tls_client.HttpClient, pageURL string, attempts int) (*http.Response, error) {
	if attempts < 1 {
		attempts = 1
	}
	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		req, err := newGetRequest(ctx, pageURL)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		if err == nil && (resp.StatusCode < 500 || attempt == attempts) {
			return resp, nil
		}
		if err == nil {
			resp.Body.Close()
			lastErr = fmt.Errorf("unexpected status %d", resp.StatusCode)
		} else {
			lastErr = err
		}
		if ctx.Err() != nil || attempt == attempts {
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
