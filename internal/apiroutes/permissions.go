package apiroutes

import (
	"context"
	"database/sql"
	"net/http"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/permissions"
)

type permissionKey struct{}

// Permission returns the policy attached by the classified registration.
func Permission(r *http.Request) permissions.Rule {
	return requestPermission(r.Context())
}

func requestPermission(ctx context.Context) permissions.Rule {
	rule, _ := ctx.Value(permissionKey{}).(permissions.Rule)
	return rule
}

// HostWake selects the registered host-wake alternative for a message stream.
func HostWake(r *http.Request) bool {
	return Permission(r).Required(permissions.HostStream) == permissions.Manager && r.URL.Query().Has("host")
}

// PinInstanceAdmin requires the current credential to be an instance
// administrator inside the mutation and on exact receipt replay.
func PinInstanceAdmin(r *http.Request, scope core.Scope, condition permissions.Condition) (core.Scope, error) {
	if Permission(r).Required(condition) != permissions.InstanceAdmin {
		return core.Scope{}, missingPermission()
	}
	return scope.RequireInstanceAdministration(), nil
}

// PinSiteSettings requires a manager of the operations home project or an
// instance administrator inside the mutation and on exact receipt replay.
func PinSiteSettings(r *http.Request, scope core.Scope, condition permissions.Condition) (core.Scope, error) {
	if Permission(r).Required(condition) != permissions.InstanceAdmin {
		return core.Scope{}, missingPermission()
	}
	return scope.RequireSiteSettings(), nil
}

// InstanceCondition uses the existing principal-level instance authority
// check at the operation's transaction boundary.
func InstanceCondition(ctx context.Context, tx *sql.Tx, scope core.Scope, condition permissions.Condition) (bool, error) {
	if requestPermission(ctx).Required(condition) != permissions.InstanceAdmin {
		return false, missingPermission()
	}
	return core.IsInstanceAdministrator(ctx, tx, scope.PrincipalID)
}

func withPermission(rule permissions.Rule, handler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), permissionKey{}, rule)))
	})
}

func missingPermission() error {
	return core.Fail("internal_error", "The route authorization policy is unavailable.", http.StatusInternalServerError)
}

// Authorize checks the credential as specified by registration. Handlers call it at the
// existing authentication point to preserve validation order and error shape.
func Authorize(store *core.Store, r *http.Request) (core.Scope, error) {
	return AuthorizeWithLifetime(store, r, r.Context())
}

// AuthorizeWithLifetime preserves the stream lifetime separately from the bounded
// authentication request. Host wake polling uses the native bearer gate.
func AuthorizeWithLifetime(store *core.Store, r *http.Request, lifetime context.Context) (core.Scope, error) {
	rule := Permission(r)
	switch rule.Gate {
	case permissions.Identity:
		return store.Authenticate(r)
	case permissions.ProjectCreator:
		return store.ProjectCreatorScope(r)
	case permissions.ProjectLifecycle:
		return store.ProjectLifecycleScope(r)
	case permissions.WakeBearer:
		return store.WakeManagerScope(r)
	}
	if HostWake(r) {
		return store.WakeManagerScope(r)
	}
	switch rule.Level {
	case permissions.Read, permissions.Write:
		return store.ScopeWithLifetime(r, string(rule.Level), lifetime)
	case permissions.Manager:
		return store.AdminScope(r)
	case permissions.InstanceAdmin:
		if r.PathValue("project_id") != "" {
			return core.Scope{}, missingPermission()
		}
		return store.AdminScope(r)
	default:
		return core.Scope{}, missingPermission()
	}
}

func AuthorizeProjectList(store *core.Store, r *http.Request) (core.Scope, string, error) {
	if Permission(r).Gate != permissions.ProjectList {
		return core.Scope{}, "", missingPermission()
	}
	return store.ProjectListScope(r)
}
