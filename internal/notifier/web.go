package notifier

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

type webServer struct {
	state *store
	cfg   *configManager
	ctrl  *checkController
}

func newConfigHandler(state *store, cfg *configManager, ctrl *checkController) http.Handler {
	s := &webServer{state: state, cfg: cfg, ctrl: ctrl}
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleRoot)
	mux.HandleFunc("/pages", s.handlePages)
	mux.HandleFunc("/pages/add", s.handleAddPage)
	mux.HandleFunc("/pages/update", s.handleUpdatePage)
	mux.HandleFunc("/pages/delete", s.handleDeletePage)
	mux.HandleFunc("/pages/status", s.handlePageStatus)
	mux.HandleFunc("/pages/check", s.handleCheckPages)
	mux.HandleFunc("/pages/bulk", s.handleBulkAction)
	mux.HandleFunc("/route", s.handleRoute)
	mux.HandleFunc("/route/default", s.handleDefaultRoute)
	mux.HandleFunc("/filters", s.handleFilters)
	mux.HandleFunc("/filters/new", s.handleFilterNew)
	mux.HandleFunc("/filters/edit", s.handleFilterEdit)
	mux.HandleFunc("/filters/save", s.handleFilterSave)
	mux.HandleFunc("/filters/delete", s.handleFilterDelete)
	mux.HandleFunc("/email", s.handleEmail)
	mux.HandleFunc("/telegram", s.handleTelegram)
	mux.HandleFunc("/settings", s.handleSettings)
	mux.Handle("/static/", staticHandler())
	return mux
}

type configView struct {
	Title            string
	Active           string
	Message          string
	PendingCount     int
	Pages            []pageView
	Scripts          []string
	DefaultRoute     routeView
	Filters          []filterView
	FilterName       string
	FilterCode       string
	FilterIsNew      bool
	FilterUsedBy     int
	Email            EmailConfig
	EmailPasswordSet bool
	TelegramTokenSet bool
	Settings         Settings
}

type routeView struct {
	System   bool
	Email    string
	Telegram string
	Script   string
}

type pageView struct {
	URL         string
	Alg         string
	System      bool
	Email       string
	Telegram    string
	Script      string
	Paused      bool
	LastChecked int64
	LastError   string
	Updating    bool
	Status      string
	StatusKind  string
}

type filterView struct {
	Name     string
	Size     string
	Modified string
	UsedBy   int
}

func (s *webServer) baseView(r *http.Request, active string) (configView, error) {
	pendingCount, err := s.state.pendingCount()
	if err != nil {
		return configView{}, err
	}
	titles := map[string]string{
		"pages":    "Pages",
		"route":    "Default route",
		"filters":  "Filters",
		"email":    "Email",
		"telegram": "Telegram",
		"settings": "Settings",
	}
	return configView{
		Title:        titles[active],
		Active:       active,
		Message:      r.URL.Query().Get("msg"),
		PendingCount: pendingCount,
	}, nil
}

func (s *webServer) handleRoot(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	http.Redirect(w, r, "/pages", http.StatusFound)
}

func (s *webServer) handlePages(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	view, err := s.baseView(r, "pages")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	cfg := s.cfg.get()
	pages, err := s.state.pageList()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	view.Scripts = availableScripts(s.state, cfg)
	for _, page := range pages {
		route := effectiveRoute(cfg, page.URL)
		rv := routeToView(route)
		updating := s.ctrl != nil && s.ctrl.updating(page.URL)
		kind, status := pageStatus(updating, page.Paused, page.LastChecked, page.LastError)
		view.Pages = append(view.Pages, pageView{
			URL:         page.URL,
			Alg:         page.Alg,
			System:      rv.System,
			Email:       rv.Email,
			Telegram:    rv.Telegram,
			Script:      rv.Script,
			Paused:      page.Paused,
			LastChecked: page.LastChecked,
			LastError:   page.LastError,
			Updating:    updating,
			Status:      status,
			StatusKind:  kind,
		})
	}
	renderPage(w, "pages", view)
}

func (s *webServer) handleAddPage(w http.ResponseWriter, r *http.Request) {
	if !requirePost(w, r) {
		return
	}
	pageURL, alg, err := parsePageForm(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	route, err := routeFromForm(s.state, r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	if err := s.state.addPage(pageURL, alg); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := s.cfg.update(func(c *Config) error {
		c.Routes[pageURL] = route
		return nil
	}); err != nil {
		if deleteErr := s.state.deletePage(pageURL); deleteErr != nil {
			log.Printf("rollback page %s: %v", pageURL, deleteErr)
		}
		http.Error(w, "save config: "+err.Error(), http.StatusInternalServerError)
		return
	}
	redirectSaved(w, r, "/pages", "Page added")
}

func (s *webServer) handleUpdatePage(w http.ResponseWriter, r *http.Request) {
	if !requirePost(w, r) {
		return
	}
	oldURL := strings.TrimSpace(r.FormValue("url"))
	if oldURL == "" {
		http.Error(w, "missing URL", http.StatusBadRequest)
		return
	}
	newURL := oldURL
	if raw, ok := r.Form["new_url"]; ok && len(raw) > 0 {
		parsed, err := parsePageURL(raw[0])
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		newURL = parsed
	}
	alg, err := parseAlg(r.FormValue("alg"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	route, err := routeFromForm(s.state, r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	if err := s.state.renamePage(oldURL, newURL); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := s.state.updatePage(newURL, alg); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := s.cfg.update(func(c *Config) error {
		if oldURL != newURL {
			delete(c.Routes, oldURL)
		}
		c.Routes[newURL] = route
		return nil
	}); err != nil {
		http.Error(w, "save config: "+err.Error(), http.StatusInternalServerError)
		return
	}
	redirectSaved(w, r, "/pages", "Page saved")
}

func (s *webServer) handleDeletePage(w http.ResponseWriter, r *http.Request) {
	if !requirePost(w, r) {
		return
	}
	pageURL := strings.TrimSpace(r.FormValue("url"))
	if pageURL == "" {
		http.Error(w, "missing URL", http.StatusBadRequest)
		return
	}
	if err := s.state.deletePage(pageURL); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err := s.cfg.update(func(c *Config) error {
		delete(c.Routes, pageURL)
		return nil
	}); err != nil {
		http.Error(w, "save config: "+err.Error(), http.StatusInternalServerError)
		return
	}
	redirectSaved(w, r, "/pages", "Page deleted")
}

func (s *webServer) handlePageStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	pages, err := s.state.pageList()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	type pageStatusResponse struct {
		Updating bool   `json:"updating"`
		Paused   bool   `json:"paused"`
		Checked  int64  `json:"checked"`
		Error    string `json:"error"`
	}
	result := make(map[string]pageStatusResponse, len(pages))
	for _, page := range pages {
		result[page.URL] = pageStatusResponse{
			Updating: s.ctrl != nil && s.ctrl.updating(page.URL),
			Paused:   page.Paused,
			Checked:  page.LastChecked,
			Error:    page.LastError,
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if err := json.NewEncoder(w).Encode(result); err != nil {
		log.Printf("write page status: %v", err)
	}
}

func (s *webServer) handleCheckPages(w http.ResponseWriter, r *http.Request) {
	if !requirePost(w, r) {
		return
	}
	urls := collectURLs(r)
	if len(urls) == 0 {
		http.Error(w, "missing URL", http.StatusBadRequest)
		return
	}
	if s.ctrl == nil || !s.ctrl.enqueue(urls) {
		http.Error(w, "check queue is busy, try again", http.StatusServiceUnavailable)
		return
	}
	redirectSaved(w, r, "/pages", fmt.Sprintf("Updating %d URL(s)", len(urls)))
}

func (s *webServer) handleBulkAction(w http.ResponseWriter, r *http.Request) {
	if !requirePost(w, r) {
		return
	}
	urls := collectURLs(r)
	if len(urls) == 0 {
		http.Error(w, "select at least one URL", http.StatusBadRequest)
		return
	}
	action := strings.TrimSpace(r.FormValue("action"))
	switch action {
	case "update":
		if s.ctrl == nil || !s.ctrl.enqueue(urls) {
			http.Error(w, "check queue is busy, try again", http.StatusServiceUnavailable)
			return
		}
		redirectSaved(w, r, "/pages", fmt.Sprintf("Updating %d URL(s)", len(urls)))
	case "pause":
		if err := s.state.setPaused(urls, true); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		redirectSaved(w, r, "/pages", fmt.Sprintf("Paused %d URL(s)", len(urls)))
	case "resume":
		if err := s.state.setPaused(urls, false); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		message := fmt.Sprintf("Resumed %d URL(s)", len(urls))
		if s.ctrl != nil && s.ctrl.enqueue(urls) {
			message += " and started update"
		}
		redirectSaved(w, r, "/pages", message)
	case "delete":
		for _, pageURL := range urls {
			if err := s.state.deletePage(pageURL); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
		if err := s.cfg.update(func(c *Config) error {
			for _, pageURL := range urls {
				delete(c.Routes, pageURL)
			}
			return nil
		}); err != nil {
			http.Error(w, "save config: "+err.Error(), http.StatusInternalServerError)
			return
		}
		redirectSaved(w, r, "/pages", fmt.Sprintf("Deleted %d URL(s)", len(urls)))
	default:
		http.Error(w, "unknown bulk action", http.StatusBadRequest)
	}
}

func collectURLs(r *http.Request) []string {
	seen := make(map[string]bool)
	var urls []string
	add := func(raw string) {
		pageURL := strings.TrimSpace(raw)
		if pageURL == "" || seen[pageURL] {
			return
		}
		seen[pageURL] = true
		urls = append(urls, pageURL)
	}
	add(r.FormValue("url"))
	if err := r.ParseForm(); err == nil {
		for _, value := range r.Form["urls"] {
			add(value)
		}
	}
	return urls
}

func (s *webServer) handleRoute(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	view, err := s.baseView(r, "route")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	cfg := s.cfg.get()
	view.Scripts = availableScripts(s.state, cfg)
	view.DefaultRoute = routeToView(cfg.Routes["*"])
	renderPage(w, "route", view)
}

func (s *webServer) handleDefaultRoute(w http.ResponseWriter, r *http.Request) {
	if !requirePost(w, r) {
		return
	}
	route, err := routeFromForm(s.state, r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := s.cfg.update(func(c *Config) error {
		c.Routes["*"] = route
		return nil
	}); err != nil {
		http.Error(w, "save config: "+err.Error(), http.StatusInternalServerError)
		return
	}
	redirectSaved(w, r, "/route", "Default route saved")
}

func (s *webServer) handleFilters(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	view, err := s.baseView(r, "filters")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	infos, err := s.state.listScriptInfo()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	cfg := s.cfg.get()
	usage := scriptUsage(cfg)
	for _, info := range infos {
		view.Filters = append(view.Filters, filterView{
			Name:     info.Name,
			Size:     humanSize(info.Size),
			Modified: info.ModTime.Format("2006-01-02 15:04"),
			UsedBy:   usage[info.Name],
		})
	}
	renderPage(w, "filters", view)
}

func (s *webServer) handleFilterNew(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	view, err := s.baseView(r, "filters")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	view.FilterIsNew = true
	view.FilterCode = starterFilter()
	renderPage(w, "filter_edit", view)
}

func (s *webServer) handleFilterEdit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if err := checkScriptFileName(name); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	source, err := s.state.readScript(name)
	if err != nil {
		if os.IsNotExist(err) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	view, err := s.baseView(r, "filters")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	view.FilterName = name
	view.FilterCode = string(source)
	view.FilterUsedBy = scriptUsage(s.cfg.get())[name]
	renderPage(w, "filter_edit", view)
}

func (s *webServer) handleFilterSave(w http.ResponseWriter, r *http.Request) {
	if !requirePost(w, r) {
		return
	}
	original := strings.TrimSpace(r.FormValue("original"))
	name, err := normalizeScriptName(r.FormValue("name"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	code := []byte(r.FormValue("code"))
	if err := validateScriptSource(name, code); err != nil {
		http.Error(w, "save filter: "+err.Error(), http.StatusBadRequest)
		return
	}

	if original == "" {
		if err := s.state.createScript(name, code); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		redirectSaved(w, r, "/filters/edit?name="+url.QueryEscape(name), "Filter created")
		return
	}

	if err := checkScriptFileName(original); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if _, err := s.state.readScript(original); err != nil {
		if os.IsNotExist(err) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if original != name {
		if err := s.state.scriptExists(name); err == nil {
			http.Error(w, fmt.Sprintf("filter %q already exists", name), http.StatusBadRequest)
			return
		}
		if err := s.state.saveScript(name, code); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if err := s.cfg.update(func(c *Config) error {
			for key, route := range c.Routes {
				if route.Script == original {
					route.Script = name
					c.Routes[key] = route
				}
			}
			return nil
		}); err != nil {
			if removeErr := s.state.removeScript(name); removeErr != nil {
				log.Printf("rollback filter %s: %v", name, removeErr)
			}
			http.Error(w, "save config: "+err.Error(), http.StatusInternalServerError)
			return
		}
		if err := s.state.removeScript(original); err != nil {
			log.Printf("remove renamed filter %s: %v", original, err)
		}
	} else if err := s.state.saveScript(name, code); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	redirectSaved(w, r, "/filters/edit?name="+url.QueryEscape(name), "Filter saved")
}

func (s *webServer) handleFilterDelete(w http.ResponseWriter, r *http.Request) {
	if !requirePost(w, r) {
		return
	}
	name := strings.TrimSpace(r.FormValue("name"))
	if err := checkScriptFileName(name); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := s.state.scriptExists(name); err != nil {
		http.NotFound(w, r)
		return
	}
	if err := s.cfg.update(func(c *Config) error {
		for key, route := range c.Routes {
			if route.Script == name {
				route.Script = ""
				c.Routes[key] = route
			}
		}
		return nil
	}); err != nil {
		http.Error(w, "save config: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if err := s.state.removeScript(name); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	redirectSaved(w, r, "/filters", "Filter deleted")
}

func (s *webServer) handleEmail(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		view, err := s.baseView(r, "email")
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		cfg := s.cfg.get()
		email := cfg.Email
		email.Password = ""
		view.Email = email
		view.EmailPasswordSet = cfg.Email.Password != ""
		renderPage(w, "email", view)
		return
	}
	if !requirePost(w, r) {
		return
	}
	email := EmailConfig{
		Host:     strings.TrimSpace(r.FormValue("host")),
		Username: strings.TrimSpace(r.FormValue("username")),
		From:     strings.TrimSpace(r.FormValue("from")),
	}
	if rawPort := strings.TrimSpace(r.FormValue("port")); rawPort != "" {
		port, err := strconv.Atoi(rawPort)
		if err != nil || port < 0 || port > 65535 {
			http.Error(w, "port must be between 0 and 65535", http.StatusBadRequest)
			return
		}
		email.Port = port
	}
	password := r.FormValue("password")
	clearPassword := r.FormValue("clear_password") != ""

	if err := s.cfg.update(func(c *Config) error {
		switch {
		case clearPassword:
			email.Password = ""
		case password != "":
			email.Password = password
		default:
			email.Password = c.Email.Password
		}
		c.Email = email
		return nil
	}); err != nil {
		http.Error(w, "save config: "+err.Error(), http.StatusInternalServerError)
		return
	}
	redirectSaved(w, r, "/email", "Email settings saved")
}

func (s *webServer) handleTelegram(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		view, err := s.baseView(r, "telegram")
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		view.TelegramTokenSet = s.cfg.get().Telegram.Token != ""
		renderPage(w, "telegram", view)
		return
	}
	if !requirePost(w, r) {
		return
	}
	token := r.FormValue("token")
	clearToken := r.FormValue("clear_token") != ""

	if err := s.cfg.update(func(c *Config) error {
		switch {
		case clearToken:
			c.Telegram.Token = ""
		case token != "":
			c.Telegram.Token = token
		}
		return nil
	}); err != nil {
		http.Error(w, "save config: "+err.Error(), http.StatusInternalServerError)
		return
	}
	redirectSaved(w, r, "/telegram", "Telegram settings saved")
}

func (s *webServer) handleSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		view, err := s.baseView(r, "settings")
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		view.Settings = s.cfg.get().Settings
		renderPage(w, "settings", view)
		return
	}
	if !requirePost(w, r) {
		return
	}
	checkInterval, err := parseIntField(r, "check_interval_seconds", "check interval", 1, 86400)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	hostDelay, err := parseIntField(r, "host_request_delay_seconds", "host request delay", 1, 3600)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	maxConcurrent, err := parseIntField(r, "max_concurrent_checks", "max concurrent checks", 1, 100)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	fetchAttempts, err := parseIntField(r, "fetch_attempts", "fetch attempts", 1, 10)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	if err := s.cfg.update(func(c *Config) error {
		c.Settings = Settings{
			CheckIntervalSeconds:    checkInterval,
			HostRequestDelaySeconds: hostDelay,
			MaxConcurrentChecks:     maxConcurrent,
			FetchAttempts:           fetchAttempts,
		}
		return nil
	}); err != nil {
		http.Error(w, "save config: "+err.Error(), http.StatusInternalServerError)
		return
	}
	redirectSaved(w, r, "/settings", "Settings saved")
}

func requirePost(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return false
	}
	return true
}

func redirectSaved(w http.ResponseWriter, r *http.Request, path, message string) {
	separator := "?"
	if strings.Contains(path, "?") {
		separator = "&"
	}
	http.Redirect(w, r, path+separator+"msg="+url.QueryEscape(message), http.StatusSeeOther)
}

func parsePageForm(r *http.Request) (string, string, error) {
	pageURL, err := parsePageURL(r.FormValue("url"))
	if err != nil {
		return "", "", err
	}
	alg, err := parseAlg(r.FormValue("alg"))
	if err != nil {
		return "", "", err
	}
	return pageURL, alg, nil
}

func parsePageURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	parsed, err := url.ParseRequestURI(raw)
	if err != nil {
		return "", fmt.Errorf("invalid URL: %w", err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", fmt.Errorf("URL must start with http:// or https://")
	}
	if parsed.Host == "" {
		return "", fmt.Errorf("URL must include a host")
	}
	return parsed.String(), nil
}

func parseAlg(raw string) (string, error) {
	alg := strings.TrimSpace(raw)
	switch alg {
	case "sha1", "sha256", "md5":
		return alg, nil
	default:
		return "", fmt.Errorf("invalid hash algorithm %q", alg)
	}
}

func parseIntField(r *http.Request, name, label string, min, max int) (int, error) {
	value, err := strconv.Atoi(strings.TrimSpace(r.FormValue(name)))
	if err != nil || value < min || value > max {
		return 0, fmt.Errorf("%s must be between %d and %d", label, min, max)
	}
	return value, nil
}

func routeFromForm(state *store, r *http.Request) (Route, error) {
	script := strings.TrimSpace(r.FormValue("script"))
	if err := state.scriptExists(script); err != nil {
		return Route{}, err
	}
	system := r.FormValue("system") != ""
	return Route{
		System:   &system,
		Email:    parseList(r.FormValue("email")),
		Telegram: parseList(r.FormValue("telegram")),
		Script:   script,
	}, nil
}

func parseList(raw string) []string {
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '\n' || r == '\r'
	})
	var list []string
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			list = append(list, part)
		}
	}
	return list
}

func routeToView(route Route) routeView {
	system := true
	if route.System != nil {
		system = *route.System
	}
	return routeView{
		System:   system,
		Email:    strings.Join(route.Email, ", "),
		Telegram: strings.Join(route.Telegram, ", "),
		Script:   route.Script,
	}
}

func effectiveRoute(cfg Config, pageURL string) Route {
	if route, ok := cfg.Routes[pageURL]; ok {
		return route
	}
	if route, ok := cfg.Routes["*"]; ok {
		return route
	}
	return Route{}
}

func scriptUsage(cfg Config) map[string]int {
	usage := make(map[string]int)
	for _, route := range cfg.Routes {
		if route.Script != "" {
			usage[route.Script]++
		}
	}
	return usage
}

func pageStatus(updating, paused bool, lastChecked int64, lastError string) (string, string) {
	if updating {
		return "updating", "updating..."
	}
	if paused {
		return "paused", "paused"
	}
	if lastError != "" {
		return "error", "error: " + lastError
	}
	if lastChecked <= 0 {
		return "new", "new"
	}
	return "updated", "updated " + relativeTime(lastChecked)
}

func relativeTime(unix int64) string {
	if unix <= 0 {
		return "never"
	}
	duration := time.Since(time.Unix(unix, 0))
	if duration < 0 {
		duration = 0
	}
	seconds := int(duration.Seconds())
	if seconds < 60 {
		if seconds == 1 {
			return "1 second ago"
		}
		return fmt.Sprintf("%d seconds ago", seconds)
	}
	minutes := seconds / 60
	if minutes < 60 {
		if minutes == 1 {
			return "1 minute ago"
		}
		return fmt.Sprintf("%d minutes ago", minutes)
	}
	hours := minutes / 60
	if hours < 24 {
		if hours == 1 {
			return "1 hour ago"
		}
		return fmt.Sprintf("%d hours ago", hours)
	}
	days := hours / 24
	if days == 1 {
		return "1 day ago"
	}
	return fmt.Sprintf("%d days ago", days)
}

func humanSize(size int64) string {
	if size < 1024 {
		return fmt.Sprintf("%d B", size)
	}
	return fmt.Sprintf("%.1f KB", float64(size)/1024)
}
