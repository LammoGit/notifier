package notifier

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/dop251/goja"
)

const (
	scriptTimeout        = 2 * time.Second
	maxScriptSize        = 256 << 10
	exampleFilterMetaKey = "example_filter_seeded"
)

func validateScriptName(name string) error {
	if name == "" {
		return nil
	}
	if filepath.Base(name) != name || name == "." || name == ".." || strings.ContainsAny(name, `/\`) || len(name) > 200 || !strings.HasSuffix(strings.ToLower(name), ".js") {
		return fmt.Errorf("invalid filter name %q", name)
	}
	return nil
}

func checkScriptFileName(name string) error {
	if err := validateScriptName(name); err != nil {
		return err
	}
	if name == "" {
		return errors.New("filter name is required")
	}
	return nil
}

func normalizeScriptName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", errors.New("filter name is required")
	}
	if !strings.HasSuffix(strings.ToLower(name), ".js") {
		name += ".js"
	}
	if err := checkScriptFileName(name); err != nil {
		return "", err
	}
	return name, nil
}

func (s *store) scriptExists(name string) error {
	if err := validateScriptName(name); err != nil {
		return err
	}
	if name == "" {
		return nil
	}
	var one int
	err := s.db.QueryRow(`SELECT 1 FROM scripts WHERE name = ?`, name).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("filter %q not found in %s", name, databaseFile)
	}
	return err
}

func (s *store) scriptNames() ([]string, error) {
	rows, err := s.db.Query(`SELECT name FROM scripts ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

func availableScripts(state *store, cfg Config) []string {
	seen := make(map[string]bool)
	var names []string
	stored, err := state.scriptNames()
	if err != nil {
		log.Printf("read filters: %v", err)
	}
	for _, name := range stored {
		seen[name] = true
		names = append(names, name)
	}
	for _, route := range cfg.Routes {
		if route.Script == "" || seen[route.Script] {
			continue
		}
		seen[route.Script] = true
		names = append(names, route.Script)
	}
	sort.Strings(names)
	return names
}

type scriptInfo struct {
	Name    string
	Size    int64
	ModTime time.Time
}

func (s *store) listScriptInfo() ([]scriptInfo, error) {
	rows, err := s.db.Query(`SELECT name, source, modified FROM scripts ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var infos []scriptInfo
	for rows.Next() {
		var name, source string
		var modified int64
		if err := rows.Scan(&name, &source, &modified); err != nil {
			return nil, err
		}
		infos = append(infos, scriptInfo{
			Name:    name,
			Size:    int64(len(source)),
			ModTime: time.Unix(modified, 0),
		})
	}
	return infos, rows.Err()
}

func (s *store) readScript(name string) ([]byte, error) {
	if err := checkScriptFileName(name); err != nil {
		return nil, err
	}
	var source string
	err := s.db.QueryRow(`SELECT source FROM scripts WHERE name = ?`, name).Scan(&source)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("filter %q not found: %w", name, os.ErrNotExist)
	}
	if err != nil {
		return nil, err
	}
	return []byte(source), nil
}

func validateScriptSource(name string, source []byte) error {
	if len(source) > maxScriptSize {
		return fmt.Errorf("filter is too large (limit %d KB)", maxScriptSize/1024)
	}
	_, err := goja.Compile(name, string(source), false)
	return err
}

func (s *store) saveScript(name string, source []byte) error {
	if err := checkScriptFileName(name); err != nil {
		return err
	}
	if err := validateScriptSource(name, source); err != nil {
		return err
	}
	_, err := s.db.Exec(
		`INSERT INTO scripts (name, source, modified) VALUES (?, ?, ?) ON CONFLICT(name) DO UPDATE SET source = excluded.source, modified = excluded.modified`,
		name, string(source), time.Now().Unix(),
	)
	return err
}

func (s *store) createScript(name string, source []byte) error {
	if err := checkScriptFileName(name); err != nil {
		return err
	}
	var one int
	err := s.db.QueryRow(`SELECT 1 FROM scripts WHERE name = ?`, name).Scan(&one)
	if err == nil {
		return fmt.Errorf("filter %q already exists", name)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	return s.saveScript(name, source)
}

func (s *store) removeScript(name string) error {
	if err := checkScriptFileName(name); err != nil {
		return err
	}
	res, err := s.db.Exec(`DELETE FROM scripts WHERE name = ?`, name)
	if err != nil {
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return fmt.Errorf("filter %q not found", name)
	}
	return nil
}

func (s *store) seedExampleFilter() error {
	var done string
	err := s.db.QueryRow(`SELECT value FROM meta WHERE key = ?`, exampleFilterMetaKey).Scan(&done)
	if err == nil && done == "1" {
		return nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var count int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM scripts`).Scan(&count); err != nil {
		return err
	}
	if count == 0 {
		if _, err := tx.Exec(
			`INSERT INTO scripts (name, source, modified) VALUES ('example.js', ?, ?)`,
			starterFilter(), time.Now().Unix(),
		); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(
		`INSERT INTO meta (key, value) VALUES (?, '1') ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		exampleFilterMetaKey,
	); err != nil {
		return err
	}
	return tx.Commit()
}

type notificationDecision struct {
	Notify   bool
	Custom   bool
	Messages []string
}

func (d notificationDecision) notificationMessages(defaultMessage string) []string {
	if !d.Notify {
		return nil
	}
	if d.Custom {
		return d.Messages
	}
	return []string{defaultMessage}
}

// runNotificationScript runs the stored filter and calls shouldNotify(input).
// Scripts with the older two-argument signature are also supported and receive
// (previousBody, currentBody, input).
func runNotificationScript(state *store, name string, input map[string]any, previousBody, currentBody []byte) (decision notificationDecision, err error) {
	source, err := state.readScript(name)
	if err != nil {
		return decision, err
	}

	vm := goja.New()
	timer := time.AfterFunc(scriptTimeout, func() {
		vm.Interrupt("execution timed out")
	})
	defer timer.Stop()
	defer func() {
		if r := recover(); r != nil {
			decision = notificationDecision{}
			err = fmt.Errorf("filter %s failed: %v", name, r)
		}
	}()

	if _, err := vm.RunScript(name, string(source)); err != nil {
		return decision, err
	}
	value, err := vm.RunString("shouldNotify")
	if err != nil {
		return decision, fmt.Errorf("define function shouldNotify(input): %w", err)
	}
	fn, ok := goja.AssertFunction(value)
	if !ok {
		return decision, errors.New("shouldNotify is not a function")
	}

	arity := 2
	if obj := value.ToObject(vm); obj != nil {
		if length := obj.Get("length"); length != nil && !goja.IsUndefined(length) && !goja.IsNull(length) {
			arity = int(length.ToInteger())
		}
	}
	inputValue := vm.ToValue(input)
	var result goja.Value
	if arity <= 1 {
		result, err = fn(goja.Undefined(), inputValue)
	} else {
		result, err = fn(goja.Undefined(), vm.ToValue(string(previousBody)), vm.ToValue(string(currentBody)), inputValue)
	}
	if err != nil {
		return decision, err
	}
	return parseNotificationDecision(result)
}

func parseNotificationDecision(result goja.Value) (notificationDecision, error) {
	switch v := result.Export().(type) {
	case bool:
		return notificationDecision{Notify: v}, nil
	case string:
		if strings.TrimSpace(v) == "" {
			return notificationDecision{}, nil
		}
		return notificationDecision{Notify: true, Custom: true, Messages: []string{v}}, nil
	case []interface{}, []string:
		messages, err := scriptStringList(v)
		if err != nil {
			return notificationDecision{}, err
		}
		if len(messages) == 0 {
			return notificationDecision{}, nil
		}
		return notificationDecision{Notify: true, Custom: true, Messages: messages}, nil
	default:
		return notificationDecision{}, fmt.Errorf("shouldNotify must return a boolean, string, or list of strings, got %v", result)
	}
}

func scriptStringList(value any) ([]string, error) {
	var items []any
	switch v := value.(type) {
	case []interface{}:
		items = v
	case []string:
		items = make([]any, len(v))
		for i, s := range v {
			items[i] = s
		}
	default:
		return nil, fmt.Errorf("expected a list of strings, got %T", value)
	}
	messages := make([]string, 0, len(items))
	for _, item := range items {
		message, ok := item.(string)
		if !ok {
			return nil, fmt.Errorf("list must contain only strings, got %T", item)
		}
		if strings.TrimSpace(message) != "" {
			messages = append(messages, message)
		}
	}
	return messages, nil
}
