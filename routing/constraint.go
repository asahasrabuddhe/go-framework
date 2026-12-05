package routing

import (
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"

	"go.laravel.com/web"
)

// Constraint reports whether a captured route parameter value is valid for a
// route. Attach constraints with [Route.Where] or [Router.Where]:
//
//	route.Get("/users/{user}", users.Show).Where("user", routing.Number)
//
// When a parameter fails its constraint, the router responds with 404 Not
// Found before running the route's middleware or handler. Omitted optional
// parameters are not checked.
type Constraint func(value string) bool

// Number matches non-empty ASCII digit strings, such as "42".
func Number(value string) bool {
	if len(value) == 0 {
		return false
	}
	for i := range len(value) {
		if value[i] < '0' || value[i] > '9' {
			return false
		}
	}

	return true
}

// Alpha matches non-empty ASCII letter strings, such as "taylor".
func Alpha(value string) bool {
	if len(value) == 0 {
		return false
	}
	for i := range len(value) {
		c := value[i]
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z') {
			return false
		}
	}

	return true
}

// AlphaNumeric matches non-empty ASCII letter and digit strings, such as
// "abc123".
func AlphaNumeric(value string) bool {
	if len(value) == 0 {
		return false
	}
	for i := range len(value) {
		c := value[i]
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9') {
			return false
		}
	}

	return true
}

// UUID matches a canonical UUID in any letter case, such as
// "9b1deb4d-3b7d-4bad-9bdd-2b0d7b3dcb6d".
func UUID(value string) bool {
	if len(value) != 36 {
		return false
	}
	if value[8] != '-' || value[13] != '-' || value[18] != '-' || value[23] != '-' {
		return false
	}
	for i := range 36 {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			continue
		}
		c := value[i]
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F') {
			return false
		}
	}

	return true
}

// ULID matches a canonical ULID in any letter case, such as
// "01ARZ3NDEKTSV4RRFFQ69G5FAV".
func ULID(value string) bool {
	if len(value) != 26 {
		return false
	}
	if value[0] < '0' || value[0] > '7' {
		return false
	}
	for i := 1; i < 26; i++ {
		c := value[i]
		if !('0' <= c && c <= '9' ||
			'a' <= c && c <= 'h' || 'j' <= c && c <= 'k' || 'm' <= c && c <= 'n' || 'p' <= c && c <= 't' || 'v' <= c && c <= 'z' ||
			'A' <= c && c <= 'H' || 'J' <= c && c <= 'K' || 'M' <= c && c <= 'N' || 'P' <= c && c <= 'T' || 'V' <= c && c <= 'Z') {
			return false
		}
	}

	return true
}

// In returns a [Constraint] that accepts only exact matches from values:
//
//	route.Get("/categories/{category}", categories.Show).
//		Where("category", routing.In("movies", "songs", "paintings"))
func In(values ...string) Constraint {
	values = slices.Clone(values)

	return func(value string) bool { return slices.Contains(values, value) }
}

// Matches returns a [Constraint] that requires the entire parameter value to
// match the regular expression pattern (implicitly anchored with ^ and $):
//
//	route.Get("/posts/{slug}", posts.Show).Where("slug", routing.Matches(`[a-z0-9-]+`))
//
// Matches panics if pattern is not a valid regular expression.
func Matches(pattern string) Constraint {
	compiled, err := regexp.Compile(`^(?:` + pattern + `)$`)
	if err != nil {
		panic(fmt.Sprintf("routing.Matches: %v", err))
	}

	return compiled.MatchString
}

// Where returns a derived [Router] that applies constraint to the path or
// domain parameter named name on every route that declares it. Routes without
// that parameter are unaffected, so you can apply shared constraints across a
// group:
//
//	route = route.Where("id", routing.Number)
//
// A constraint set directly on a [Route] via [Route.Where] overrides the
// router's constraint for the same parameter.
func (rt *Router) Where(name string, constraint Constraint) *Router {
	scoped := rt.derive()
	scoped.scope.wheres = with(rt.scope.wheres, name, constraint)

	return scoped
}

// Where restricts the route's parameter name to values accepted by constraint.
// Requests with non-matching values receive 404 Not Found before the route's
// middleware or handler runs:
//
//	route.Get("/users/{user}", users.Show).Where("user", routing.Number)
//
// [Router.Handler] returns an error if the route does not declare a parameter
// named name.
func (route *Route) Where(name string, constraint Constraint) *Route {
	route.wheres = with(route.wheres, name, constraint)
	route.own = append(route.own, name)

	return route
}

// with returns a copy of wheres with name's constraint set, so routers
// derived from one another don't share a map.
func with(wheres map[string]Constraint, name string, constraint Constraint) map[string]Constraint {
	copied := maps.Clone(wheres)
	if copied == nil {
		copied = map[string]Constraint{}
	}
	copied[name] = constraint

	return copied
}

// checkWheres reports a constraint the route set on a parameter that it
// doesn't have.
func (route *Route) checkWheres(params []string) error {
	for _, name := range route.own {
		if !slices.Contains(params, name) {
			return fmt.Errorf("it restricts the parameter %q, but the route has no such parameter", name)
		}
	}

	return nil
}

// constrained returns handler behind the route's constraints, or handler
// itself when it has none. The constraints run before the route's
// middleware, so a value that doesn't fit is a 404 as an unknown path is.
func (route *Route) constrained(handler web.Handler) web.Handler {
	if len(route.wheres) == 0 {
		return handler
	}

	return func(r *web.Request) *web.Response {
		for name, fits := range route.wheres {
			if value := r.PathValue(name); value != "" && !fits(value) {
				return web.Abort(http.StatusNotFound)
			}
		}

		return handler(r)
	}
}
