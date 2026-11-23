// Package web implements the server-rendered management UI.
package web

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"uptimer/internal/config"
	"uptimer/internal/model"
	"uptimer/internal/notify"
	"uptimer/internal/scheduler"
	"uptimer/internal/store"
)

//go:embed templates/*.html
var templatesFS embed.FS

//go:embed static
var staticFS embed.FS

type ctxKey int

const sessionKey ctxKey = 1

type Server struct {
	store      *store.Store
	sched      *scheduler.Scheduler
	dispatcher *notify.Dispatcher
	loc        *time.Location
	auth       *auth
	pages      map[string]*template.Template
	handler    http.Handler
}

func New(cfg *config.Config, st *store.Store, sched *scheduler.Scheduler, d *notify.Dispatcher) (*Server, error) {
	s := &Server{
		store: st, sched: sched, dispatcher: d, loc: cfg.Location,
		auth: &auth{
			user: cfg.AdminUser, password: cfg.AdminPassword, hash: []byte(cfg.AdminPasswordHash),
			secret: cfg.SecretKey, secure: cfg.SecureCookie, failures: map[string][]time.Time{},
		},
		pages: map[string]*template.Template{},
	}
	if err := s.parseTemplates(); err != nil {
		return nil, err
	}
	s.routes()
	return s, nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.handler.ServeHTTP(w, r) }

func (s *Server) parseTemplates() error {
	funcs := s.funcs()
	pages := []string{"login", "index", "monitor_form", "monitor_detail", "notifications", "notification_form"}
	for _, p := range pages {
		t, err := template.New("layout.html").Funcs(funcs).ParseFS(templatesFS, "templates/layout.html", "templates/"+p+".html")
		if err != nil {
			return fmt.Errorf("template %s: %w", p, err)
		}
		s.pages[p] = t
	}
	return nil
}

func (s *Server) routes() {
	mux := http.NewServeMux()
	static, _ := fs.Sub(staticFS, "static")
	fileServer := http.StripPrefix("/static/", http.FileServerFS(static))
	mux.Handle("GET /static/", cacheControl(fileServer))
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("GET /login", s.loginForm)
	mux.HandleFunc("POST /login", s.login)

	authed := http.NewServeMux()
	authed.HandleFunc("POST /logout", s.logout)
	authed.HandleFunc("GET /{$}", s.index)
	authed.HandleFunc("GET /fragment/monitors", s.monitorRows)
	authed.HandleFunc("GET /monitors/new", s.newMonitor)
	authed.HandleFunc("POST /monitors", s.saveMonitor)
	authed.HandleFunc("GET /monitors/{id}", s.monitorDetail)
	authed.HandleFunc("GET /monitors/{id}/edit", s.editMonitor)
	authed.HandleFunc("GET /monitors/{id}/clone", s.cloneMonitor)
	authed.HandleFunc("POST /monitors/{id}", s.saveMonitor)
	authed.HandleFunc("POST /monitors/{id}/delete", s.deleteMonitor)
	authed.HandleFunc("POST /monitors/{id}/toggle", s.toggleMonitor)
	authed.HandleFunc("POST /monitors/{id}/check", s.checkMonitor)
	authed.HandleFunc("GET /notifications", s.notifications)
	authed.HandleFunc("GET /notifications/new", s.newNotification)
	authed.HandleFunc("POST /notifications", s.saveNotification)
	authed.HandleFunc("GET /notifications/{id}/edit", s.editNotification)
	authed.HandleFunc("POST /notifications/{id}", s.saveNotification)
	authed.HandleFunc("POST /notifications/{id}/delete", s.deleteNotification)
	authed.HandleFunc("POST /notifications/{id}/test", s.testNotification)
	mux.Handle("/", s.requireAuth(authed))

	s.handler = securityHeaders(mux)
}

func cacheControl(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable") // URLs carry ?v=<content hash>
		h.ServeHTTP(w, r)
	})
}

func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hd := w.Header()
		hd.Set("X-Content-Type-Options", "nosniff")
		hd.Set("X-Frame-Options", "DENY")
		hd.Set("Referrer-Policy", "same-origin")
		hd.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; frame-ancestors 'none'")
		h.ServeHTTP(w, r)
	})
}

func (s *Server) requireAuth(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sess, ok := s.auth.session(r)
		if !ok {
			if r.Header.Get("X-Requested-With") == "fetch" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		if r.Method == http.MethodPost && !s.auth.validCSRF(r, sess) {
			http.Error(w, "invalid CSRF token, reload the page", http.StatusForbidden)
			return
		}
		h.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), sessionKey, sess)))
	})
}

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	if err := s.store.Ping(ctx); err != nil {
		http.Error(w, "db: "+err.Error(), http.StatusServiceUnavailable)
		return
	}
	_, _ = w.Write([]byte("ok"))
}

// pageData is passed to every template.
type pageData struct {
	Title string
	CSRF  string
	Flash string
	Nav   string
	Data  any
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, page, nav, title string, data any) {
	s.renderStatus(w, r, http.StatusOK, page, nav, title, data)
}

func (s *Server) renderStatus(w http.ResponseWriter, r *http.Request, code int, page, nav, title string, data any) {
	pd := pageData{Title: title, Nav: nav, Data: data, Flash: r.URL.Query().Get("flash")}
	if sess, ok := r.Context().Value(sessionKey).(string); ok {
		pd.CSRF = s.auth.csrfToken(sess)
	}
	var buf bytes.Buffer
	if err := s.pages[page].ExecuteTemplate(&buf, "layout.html", pd); err != nil {
		slog.Error("render", "page", page, "err", err)
		http.Error(w, "template error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	_, _ = buf.WriteTo(w)
}

func (s *Server) serverError(w http.ResponseWriter, err error) {
	slog.Error("request failed", "err", err)
	http.Error(w, "internal error: "+err.Error(), http.StatusInternalServerError)
}

func pathID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id, err == nil && id > 0
}

func redirectFlash(w http.ResponseWriter, r *http.Request, to, flash string) {
	if flash != "" {
		sep := "?"
		if strings.Contains(to, "?") {
			sep = "&"
		}
		to += sep + "flash=" + template.URLQueryEscaper(flash)
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// ---------- auth handlers ----------

func (s *Server) loginForm(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.auth.session(r); ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	s.render(w, r, "login", "", "Login", nil)
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if s.auth.tooManyFailures(ip, false) {
		s.renderStatus(w, r, http.StatusTooManyRequests, "login", "", "Login", "Too many attempts, try again later")
		return
	}
	if !s.auth.checkCredentials(r.PostFormValue("username"), r.PostFormValue("password")) {
		s.auth.tooManyFailures(ip, true)
		time.Sleep(500 * time.Millisecond)
		s.renderStatus(w, r, http.StatusUnauthorized, "login", "", "Login", "Invalid username or password")
		return
	}
	s.auth.issue(w)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	s.auth.clear(w)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// ---------- notifications ----------

func (s *Server) notifications(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.ListNotifications(r.Context())
	if err != nil {
		s.serverError(w, err)
		return
	}
	s.render(w, r, "notifications", "notifications", "Notifications", list)
}

type notificationForm struct {
	N      *model.Notification
	Errors map[string]string
}

func (s *Server) newNotification(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, "notification_form", "notifications", "New notification", notificationForm{N: &model.Notification{}})
}

func (s *Server) editNotification(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	n, err := s.store.GetNotification(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	} else if err != nil {
		s.serverError(w, err)
		return
	}
	s.render(w, r, "notification_form", "notifications", "Edit notification", notificationForm{N: n})
}

func (s *Server) saveNotification(w http.ResponseWriter, r *http.Request) {
	n := &model.Notification{
		Name:      strings.TrimSpace(r.PostFormValue("name")),
		BotToken:  strings.TrimSpace(r.PostFormValue("bot_token")),
		ChatID:    strings.TrimSpace(r.PostFormValue("chat_id")),
		Silent:    r.PostFormValue("silent") == "on",
		IsDefault: r.PostFormValue("is_default") == "on",
	}
	if id, ok := pathID(r); ok {
		n.ID = id
		if n.BotToken == "" { // keep existing token when the field is left empty
			if old, err := s.store.GetNotification(r.Context(), id); err == nil {
				n.BotToken = old.BotToken
			}
		}
	}
	errs := map[string]string{}
	if n.Name == "" {
		errs["name"] = "required"
	}
	if n.BotToken == "" || !strings.Contains(n.BotToken, ":") {
		errs["bot_token"] = "bot token looks like 123456:ABC..."
	}
	if n.ChatID == "" {
		errs["chat_id"] = "required"
	}
	if t := strings.TrimSpace(r.PostFormValue("thread_id")); t != "" {
		v, err := strconv.ParseInt(t, 10, 64)
		if err != nil {
			errs["thread_id"] = "must be a number"
		}
		n.ThreadID = v
	}
	if len(errs) > 0 {
		s.renderStatus(w, r, http.StatusUnprocessableEntity, "notification_form", "notifications", "Notification", notificationForm{N: n, Errors: errs})
		return
	}
	if err := s.store.SaveNotification(r.Context(), n); err != nil {
		s.serverError(w, err)
		return
	}
	redirectFlash(w, r, "/notifications", "Saved")
}

func (s *Server) deleteNotification(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if err := s.store.DeleteNotification(r.Context(), id); err != nil {
		s.serverError(w, err)
		return
	}
	s.reloadAll(r.Context())
	redirectFlash(w, r, "/notifications", "Deleted")
}

func (s *Server) testNotification(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	n, err := s.store.GetNotification(r.Context(), id)
	if err != nil {
		s.serverError(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	text := notify.Format(notify.Event{Kind: notify.KindTest, Monitor: &model.Monitor{}, At: time.Now()}, s.loc)
	if err := s.dispatcher.SendNow(ctx, n, text); err != nil {
		redirectFlash(w, r, "/notifications", "Test failed: "+err.Error())
		return
	}
	redirectFlash(w, r, "/notifications", "Test message sent to "+n.Name)
}

// reloadAll refreshes monitors in the scheduler (e.g. after notification links changed).
func (s *Server) reloadAll(ctx context.Context) {
	monitors, err := s.store.ListMonitors(ctx)
	if err != nil {
		slog.Error("reload monitors", "err", err)
		return
	}
	for _, m := range monitors {
		s.sched.UpdateNotifications(m.ID, m.NotificationIDs)
	}
}
