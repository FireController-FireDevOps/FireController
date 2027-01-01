package apiroutes

import (
	"context"
	"net/http"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/permissions"
)

type permissionKey struct{}

// Permission returns the rule attached when the request's route was mounted.
func Permission(r *http.Request) permissions.Rule {
	rule, _ := r.Context().Value(permissionKey{}).(permissions.Rule)
	return rule
}

func withPermission(rule permissions.Rule, handler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), permissionKey{}, rule)))
	})
}

// Authorize admits the request by its route's rule. Handlers call it where they
// authenticate, so each keeps its own order of checks and error shape.
func Authorize(store *core.Store, r *http.Request) (core.Scope, error) {
	return AuthorizeWithLifetime(store, r, r.Context())
}

// AuthorizeWithLifetime keeps a stream's lifetime separate from its bounded
// authentication request.
func AuthorizeWithLifetime(store *core.Store, r *http.Request, lifetime context.Context) (core.Scope, error) {
	rule := Permission(r)
	switch rule.Gate {
	case permissions.ProjectList:
		return store.ProjectListScope(r)
	case permissions.ProjectCreator:
		return store.ProjectCreatorScope(r)
	case permissions.Identity:
		return store.Authenticate(r)
	case permissions.ProjectLifecycle:
		return store.ProjectLifecycleScope(r)
	case permissions.RetainedRead:
		return store.RetainedProjectReadScope(r, "admin")
	case permissions.WakeBearer:
		return store.WakeManagerScope(r)
	case permissions.Standard:
		switch rule.Level {
		case permissions.Read, permissions.Write:
			return store.ScopeWithLifetime(r, string(rule.Level), lifetime)
		case permissions.Manager, permissions.InstanceAdmin:
			return store.AdminScope(r)
		}
	}
	return core.Scope{}, core.Fail("internal_error", "The route authorization policy is unavailable.", http.StatusInternalServerError)
}
