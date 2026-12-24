package apiserver

import (
	"regexp"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/vamsiramakrishnan/aiplex/internal/testutil/guides"
)

var (
	guideRoute = regexp.MustCompile("\\b(GET|POST|PUT|PATCH|DELETE) (/(?:api|ap|auth|internal|otlp|healthz|readyz)\\b[^\\s`\"',;)|?[]*)")
	routeParam = regexp.MustCompile(`\{[^}]*\}|<[^>]*>`)
)

// Only routes that a guide writes with their method are checked: a path alone often
// names a group of routes.
func TestGuideRoutesExist(t *testing.T) {
	router := newAuthzServer(t).handler.(chi.Routes)
	checked := 0
	for page, text := range guides.Pages(t) {
		for _, m := range guideRoute.FindAllStringSubmatchIndex(text, -1) {
			method, route := text[m[2]:m[3]], text[m[4]:m[5]]
			path := strings.TrimRight(routeParam.ReplaceAllString(route, "x"), ".:")
			if strings.ContainsAny(path, "*…") || strings.Contains(path, "...") {
				continue // names a family of routes
			}
			checked++
			if !router.Match(chi.NewRouteContext(), method, path) {
				t.Errorf("%s:%d: no route %s %s", page, 1+strings.Count(text[:m[0]], "\n"), method, route)
			}
		}
	}
	if checked < 300 {
		t.Fatalf("only %d routes found", checked)
	}
}
