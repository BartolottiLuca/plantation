package web

import (
	"embed"
	"html/template"
	"log/slog"
	"net/http"

	"github.com/BartolottiLuca/plantation/internal/domain"
)

//go:embed templates/*.html
var templateFS embed.FS

// static/htmx.min.js is HTMX 2.0.4, vendored so the pod needs no CDN.
//
//go:embed static/*
var staticFS embed.FS

func parsePages() map[string]*template.Template {
	names := []string{
		"dashboard.html", "plants.html", "detail.html", "form.html", "settings_household.html", "settings_rooms.html", "settings_tado.html", "settings_diagnostics.html",
		"settings_people.html", "settings_account.html", "sign_in.html", "sign_in_link.html", "welcome.html",
		"species_list.html", "species_ask.html", "species_form.html", "species_drafting.html",
	}
	out := make(map[string]*template.Template, len(names))
	for _, name := range names {
		out[name] = template.Must(
			template.New(name).Funcs(template.FuncMap{
				"fieldErr": fieldErr,
				"selected": selectedAttr,
				"checked":  checkedAttr,
			}).ParseFS(templateFS, "templates/layout.html", "templates/fragments.html", "templates/"+name),
		)
	}
	return out
}

func fieldErr(m map[string]string, key string) string {
	if m == nil {
		return ""
	}
	return m[key]
}

func selectedAttr(got, want string) string {
	if got == want {
		return "selected"
	}
	return ""
}

func checkedAttr(got, want string) string {
	if got == want {
		return "checked"
	}
	return ""
}

type page struct {
	DigestFailed bool
	Nav          string
	Tab          string // which of the settings pages this is
	// HouseholdID goes into every form that creates something or changes a
	// setting, so that write can tell it was rendered for another (SPEC §19).
	HouseholdID string
	// SignIn is whether this deployment has accounts.
	SignIn bool
	// Bare leaves out the navigation, for somebody with no household.
	Bare bool
	// StaticQuery busts Cloudflare's default cache of .css/.js: those are keyed
	// by path, so a new image serving the same /static/style.css stays beige.
	StaticQuery string
}

func (s *Server) page(r *http.Request, hh domain.Household, nav string) page {
	return page{
		Nav: nav, HouseholdID: hh.ID.String(), SignIn: s.Identity != nil,
		DigestFailed: s.digestFailed(r.Context(), hh), StaticQuery: Version,
	}
}

func (s *Server) settingsPage(r *http.Request, hh domain.Household, tab string) page {
	p := s.page(r, hh, "settings")
	p.Tab = tab
	return p
}

func (s *Server) render(w http.ResponseWriter, status int, name string, data any) {
	t := s.pages[name]
	if t == nil {
		slog.Error("unknown template", "page", name)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	if s.Identity != nil {
		// Going back after signing out must not show the page again.
		w.Header().Set("Cache-Control", "no-store")
	}
	w.WriteHeader(status)
	if err := t.ExecuteTemplate(w, "layout", data); err != nil {
		slog.Error("executing template", "page", name, "err", err)
	}
}

func (s *Server) notFound(w http.ResponseWriter) {
	http.Error(w, "not found", http.StatusNotFound)
}

func (s *Server) internal(w http.ResponseWriter, hh domain.Household, msg string, err error) {
	slog.Error(msg, "household_id", hh.ID.String(), "err", err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}
