package notifier

import (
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
	scriptsDir    = "scripts"
	scriptTimeout = 2 * time.Second
	maxScriptSize = 256 << 10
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

func scriptExists(name string) error {
	if err := validateScriptName(name); err != nil {
		return err
	}
	if name == "" {
		return nil
	}
	info, err := os.Stat(filepath.Join(scriptsDir, name))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("filter %q not found in %s/", name, scriptsDir)
		}
		return err
	}
	if info.IsDir() {
		return fmt.Errorf("filter %q is a directory", name)
	}
	return nil
}

func listScripts() []string {
	infos, err := listScriptInfo()
	if err != nil {
		log.Printf("read filters directory: %v", err)
		return nil
	}
	names := make([]string, 0, len(infos))
	for _, info := range infos {
		names = append(names, info.Name)
	}
	return names
}

type scriptInfo struct {
	Name    string
	Size    int64
	ModTime time.Time
}

func listScriptInfo() ([]scriptInfo, error) {
	entries, err := os.ReadDir(scriptsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var infos []scriptInfo
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(strings.ToLower(name), ".js") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return nil, err
		}
		infos = append(infos, scriptInfo{Name: name, Size: info.Size(), ModTime: info.ModTime()})
	}
	sort.Slice(infos, func(i, j int) bool { return infos[i].Name < infos[j].Name })
	return infos, nil
}

func availableScripts(cfg Config) []string {
	seen := make(map[string]bool)
	var names []string
	for _, name := range listScripts() {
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

func readScript(name string) ([]byte, error) {
	if err := checkScriptFileName(name); err != nil {
		return nil, err
	}
	return os.ReadFile(filepath.Join(scriptsDir, name))
}

func validateScriptSource(name string, source []byte) error {
	if len(source) > maxScriptSize {
		return fmt.Errorf("filter is too large (limit %d KB)", maxScriptSize/1024)
	}
	_, err := goja.Compile(name, string(source), false)
	return err
}

func writeScriptFile(name string, source []byte) error {
	if err := checkScriptFileName(name); err != nil {
		return err
	}
	if err := validateScriptSource(name, source); err != nil {
		return err
	}
	if err := os.MkdirAll(scriptsDir, 0o755); err != nil {
		return err
	}

	tmp, err := os.CreateTemp(scriptsDir, ".filter-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if _, err := tmp.Write(source); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		return err
	}
	return os.Rename(tmpName, filepath.Join(scriptsDir, name))
}

func createScript(name string, source []byte) error {
	if err := checkScriptFileName(name); err != nil {
		return err
	}
	if err := scriptExists(name); err == nil {
		return fmt.Errorf("filter %q already exists", name)
	}
	return writeScriptFile(name, source)
}

func removeScript(name string) error {
	if err := checkScriptFileName(name); err != nil {
		return err
	}
	if err := scriptExists(name); err != nil {
		return err
	}
	return os.Remove(filepath.Join(scriptsDir, name))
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

// runNotificationScript runs scripts/<name> and calls shouldNotify(input).
// Scripts with the older two-argument signature are also supported and receive
// (previousBody, currentBody, input).
func runNotificationScript(name string, input map[string]any, previousBody, currentBody []byte) (decision notificationDecision, err error) {
	source, err := readScript(name)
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
