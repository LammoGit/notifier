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
	"io"
	"net/http"
	u "net/url"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/gen2brain/beeep"
)

// hashReader returns hash of of readers contents using specified algorithm
func hashReader(r io.Reader, alg string) ([]byte, error) {
	switch alg {
	case "sha1":
		hash := sha1.New()
		if _, err := io.Copy(hash, r); err != nil {
			return nil, fmt.Errorf("failed to read body: %w", err)
		}
		return hash.Sum(nil), nil
	case "sha256":
		hash := sha256.New()
		if _, err := io.Copy(hash, r); err != nil {
			return nil, fmt.Errorf("failed to read body: %w", err)
		}
		return hash.Sum(nil), nil
	case "md5":
		hash := md5.New()
		if _, err := io.Copy(hash, r); err != nil {
			return nil, fmt.Errorf("failed to read body: %w", err)
		}
		return hash.Sum(nil), nil
	default:
		return nil, fmt.Errorf("unsupported hashing algorithm: %s", alg)
	}
}

// PageTarget notification target page info
type PageTarget struct {
	URL  string
	Alg  string
	Hash []byte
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
			URL:  parsedURL.String(),
			Alg:  field[1],
			Hash: hash,
		})
	}

	var wg sync.WaitGroup
	client := &http.Client{Timeout: 10 * time.Second}

	for _, targets := range hostTargets {
		wg.Add(1)
		go func(pages []PageTarget) {
			defer wg.Done()

			ticker := time.NewTicker(time.Second)
			defer ticker.Stop()

			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					for idx := range pages {
						checkPage(ctx, client, &pages[idx])
					}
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
func checkPage(ctx context.Context, client *http.Client, target *PageTarget) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.URL, nil)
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

	newHash, err := hashReader(resp.Body, target.Alg)
	if err != nil {
		fmt.Printf("Error hashing %s: %v\n", target.URL, err)
		return
	}

	if target.Hash == nil || !bytes.Equal(target.Hash, newHash) {
		msg := fmt.Sprintf("URL %s has been updated!", target.URL)
		beeep.Notify(target.URL, msg, []byte{})
		target.Hash = newHash
		fmt.Printf("(%s) %s\n", base64.RawStdEncoding.EncodeToString(newHash), msg)
	}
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
