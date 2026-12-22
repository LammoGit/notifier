package notifier

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	u "net/url"

	_ "github.com/mattn/go-sqlite3"
)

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
			hash BLOB,
			body BLOB,
			paused INTEGER NOT NULL DEFAULT 0,
			last_checked INTEGER NOT NULL DEFAULT 0,
			last_error TEXT NOT NULL DEFAULT ''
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
	return s.ensurePageColumns()
}

func (s *store) ensurePageColumns() error {
	rows, err := s.db.Query(`PRAGMA table_info(pages)`)
	if err != nil {
		return err
	}
	defer rows.Close()

	has := make(map[string]bool)
	for rows.Next() {
		var cid int
		var name, columnType string
		var notNull, pk int
		var defaultValue any
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &pk); err != nil {
			return err
		}
		has[name] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	columns := []struct {
		name string
		def  string
	}{
		{"body", "BLOB"},
		{"paused", "INTEGER NOT NULL DEFAULT 0"},
		{"last_checked", "INTEGER NOT NULL DEFAULT 0"},
		{"last_error", "TEXT NOT NULL DEFAULT ''"},
	}
	addedLastChecked := false
	for _, column := range columns {
		if has[column.name] {
			continue
		}
		if _, err := s.db.Exec(`ALTER TABLE pages ADD COLUMN ` + column.name + ` ` + column.def); err != nil {
			return err
		}
		if column.name == "last_checked" {
			addedLastChecked = true
		}
	}
	if addedLastChecked {
		if _, err := s.db.Exec(`UPDATE pages SET last_checked = ? WHERE last_checked = 0 AND hash IS NOT NULL`, time.Now().Unix()); err != nil {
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

func (s *store) pages() ([]PageTarget, error) {
	rows, err := s.db.Query(`SELECT url, alg, hash, body, paused, last_checked, last_error FROM pages ORDER BY rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var pages []PageTarget
	for rows.Next() {
		var page PageTarget
		var paused int
		if err := rows.Scan(&page.URL, &page.Alg, &page.Hash, &page.Body, &paused, &page.LastChecked, &page.LastError); err != nil {
			return nil, err
		}
		page.Paused = paused != 0
		pages = append(pages, page)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return pages, nil
}

func (s *store) pageList() ([]PageTarget, error) {
	rows, err := s.db.Query(`SELECT url, alg, paused, last_checked, last_error FROM pages ORDER BY rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var pages []PageTarget
	for rows.Next() {
		var page PageTarget
		var paused int
		if err := rows.Scan(&page.URL, &page.Alg, &paused, &page.LastChecked, &page.LastError); err != nil {
			return nil, err
		}
		page.Paused = paused != 0
		pages = append(pages, page)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return pages, nil
}

func (s *store) setPaused(urls []string, paused bool) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	value := 0
	if paused {
		value = 1
	}
	for _, pageURL := range urls {
		if _, err := tx.Exec(`UPDATE pages SET paused = ? WHERE url = ?`, value, pageURL); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *store) isPaused(pageURL string) (bool, error) {
	var paused int
	err := s.db.QueryRow(`SELECT paused FROM pages WHERE url = ?`, pageURL).Scan(&paused)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return paused != 0, nil
}

func isPagePaused(state *store, pageURL string) bool {
	paused, err := state.isPaused(pageURL)
	if err != nil {
		fmt.Printf("Error checking pause state for %s: %v\n", pageURL, err)
		return false
	}
	return paused
}

func (s *store) addPage(pageURL, alg string) error {
	res, err := s.db.Exec(`INSERT OR IGNORE INTO pages (url, alg, hash) VALUES (?, ?, NULL)`, pageURL, alg)
	if err != nil {
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return errors.New("URL is already tracked")
	}
	return nil
}

func (s *store) updatePage(pageURL, alg string) error {
	var oldAlg string
	err := s.db.QueryRow(`SELECT alg FROM pages WHERE url = ?`, pageURL).Scan(&oldAlg)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("page not found")
	}
	if err != nil {
		return err
	}
	if oldAlg == alg {
		return nil
	}
	_, err = s.db.Exec(`UPDATE pages SET alg = ?, hash = NULL, last_checked = 0, last_error = '' WHERE url = ?`, alg, pageURL)
	return err
}

func (s *store) renamePage(oldURL, newURL string) error {
	if oldURL == newURL {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var exists int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM pages WHERE url = ?`, newURL).Scan(&exists); err != nil {
		return err
	}
	if exists > 0 {
		return errors.New("URL is already tracked")
	}
	res, err := tx.Exec(
		`UPDATE pages SET url = ?, hash = NULL, body = NULL, last_checked = 0, last_error = '' WHERE url = ?`,
		newURL, oldURL,
	)
	if err != nil {
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return errors.New("page not found")
	}
	if _, err := tx.Exec(`UPDATE pending SET url = ? WHERE url = ?`, newURL, oldURL); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *store) deletePage(pageURL string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`DELETE FROM pages WHERE url = ?`, pageURL); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM pending WHERE url = ?`, pageURL); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *store) updateBody(pageURL string, body []byte) error {
	_, err := s.db.Exec(`UPDATE pages SET body = ?, last_checked = ?, last_error = '' WHERE url = ?`, body, time.Now().Unix(), pageURL)
	return err
}

func (s *store) markChecked(pageURL string) error {
	_, err := s.db.Exec(`UPDATE pages SET last_checked = ?, last_error = '' WHERE url = ?`, time.Now().Unix(), pageURL)
	return err
}

func (s *store) setPageError(pageURL, message string) error {
	_, err := s.db.Exec(`UPDATE pages SET last_error = ? WHERE url = ?`, message, pageURL)
	return err
}

func (s *store) commitChange(pageURL string, newHash, newBody []byte, items []PendingNotification) ([]PendingNotification, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	res, err := tx.Exec(`UPDATE pages SET hash = ?, body = ?, last_checked = ?, last_error = '' WHERE url = ?`, newHash, newBody, time.Now().Unix(), pageURL)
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
