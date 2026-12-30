package reviewexec

import (
	"context"
	"net/http"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func reviewRead[T any](e *Engine, read func(context.Context, core.Scope) (T, error)) http.HandlerFunc {
	return e.readWithoutQuery(func(r *http.Request, scope core.Scope) (any, error) {
		return read(r.Context(), scope)
	})
}

func reviewReadByID[T any](e *Engine, key string, read func(context.Context, core.Scope, string) (T, error)) http.HandlerFunc {
	return e.readWithoutQuery(func(r *http.Request, scope core.Scope) (any, error) {
		return read(r.Context(), scope, r.PathValue(key))
	})
}

// These reads authorize before rejecting query fields or looking up a resource.
func (e *Engine) readWithoutQuery(read func(*http.Request, core.Scope) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(e.store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		if _, err := core.QueryKeys(r, "validation_failed"); err != nil {
			core.WriteError(w, err)
			return
		}
		value, err := read(r, scope)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, http.StatusOK, value)
	}
}
