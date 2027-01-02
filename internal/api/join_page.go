package api

import (
	"bytes"
	_ "embed"
	"html/template"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/rs/zerolog/log"
)

// JoinPage is the page behind the link that an administrator sends to a team.
// It is public, holds no secret, and shows the one command that connects a
// person's Claude Code and Codex. It does not read the store: an access point
// that does not exist gets the same page, so the link reveals nothing, and a
// whole company can open it at once.
type JoinPage struct {
	// PublicURL is the configured address of the deployment. The command never
	// contains the Host header of the request.
	PublicURL string
}

//go:embed join_page.html
var joinPageHTML string

var (
	joinPageTemplate    = template.Must(template.New("join").Parse(joinPageHTML))
	joinProviderPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

// Mount registers GET /join and GET /join/{id}.
func (p JoinPage) Mount(r chi.Router) {
	r.Get("/join", p.serve)
	r.Get("/join/*", p.serve)
}

// JoinURL is the link for the access point id.
func JoinURL(publicURL, id string) string { return publicURL + "/join/" + id }

func (p JoinPage) serve(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSuffix(chi.URLParam(r, "*"), "/")
	query, err := url.ParseQuery(r.URL.RawQuery)
	provider := query.Get("provider")
	if err != nil || id != "" && !accessPointIDPattern.MatchString(id) || provider != "" && !joinProviderPattern.MatchString(provider) {
		Error(w, r, http.StatusNotFound, "NOT_FOUND", "this is not a join link")
		return
	}
	if p.PublicURL == "" {
		Error(w, r, http.StatusConflict, "PUBLIC_URL_REQUIRED", "the join page needs the configured public URL, which is not set")
		return
	}
	link := p.PublicURL + "/join"
	if id != "" {
		link = JoinURL(p.PublicURL, id)
	}
	if provider != "" {
		link = `"` + link + "?provider=" + provider + `"` // a shell would expand the question mark
	}
	var page bytes.Buffer
	if err := joinPageTemplate.Execute(&page, map[string]string{"Command": "aiplex join " + link}); err != nil {
		log.Ctx(r.Context()).Error().Err(err).Msg("join page")
		Error(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "the page could not be made")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(page.Bytes())
}
