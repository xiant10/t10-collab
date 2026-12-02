// Package telemetry exports request traces over OTLP, with t10-modkit's
// telemetry. What's this service's own is here: its name.
package telemetry

import (
	"context"
	"net/http"

	shared "github.com/xiant10/t10-modkit/telemetry"
)

const serviceName = "t10-collab"

// Setup starts the exporter and returns a shutdown that flushes it.
func Setup(ctx context.Context, endpoint string) (func(context.Context) error, error) {
	return shared.Setup(ctx, serviceName, endpoint)
}

// Wrap traces one route, named by its pattern, and marks its chat session.
func Wrap(pattern string, next http.Handler) http.Handler {
	return shared.Wrap(pattern, traced(next))
}

// WithTenant marks ctx with the tenant a request acts in, once auth knows it,
// so every line logged with it carries tenant_id, the request's own line too.
func WithTenant(ctx context.Context, tenant string) context.Context {
	NoteTenant(ctx, tenant)
	return shared.WithTenant(ctx, tenant)
}

// NoteTenant gives the request's own line the tenant, where the handler can't
// pass a new context on.
func NoteTenant(ctx context.Context, tenant string) {
	if ids, ok := ctx.Value(lineKey{}).(*lineIDs); ok {
		ids.tenant = tenant
	}
}

// lineIDs is what a request's own line, logged after the handler, takes from
// inside it: the route's traced context and the tenant.
type lineIDs struct {
	ctx    context.Context
	tenant string
}

type lineKey struct{}

// Logged logs each request with the trace and tenant IDs its handler had,
// through log, which gets the context to log with.
func Logged(next http.Handler, log func(ctx context.Context, r *http.Request, status int)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ids := &lineIDs{}
		rec := &recorder{ResponseWriter: w, status: http.StatusOK}
		// The mux sets the pattern on the request it gets, so the line reads this one.
		inner := r.WithContext(context.WithValue(r.Context(), lineKey{}, ids))
		next.ServeHTTP(rec, inner)
		log(LineContext(inner.Context()), inner, rec.status)
	})
}

type recorder struct {
	http.ResponseWriter
	status int
}

func (r *recorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

// LineContext is the context a line about the whole request logs with after
// its handler ran, as the request's own line does: the route's trace and the
// tenant once known. Outside Logged it is ctx.
func LineContext(ctx context.Context) context.Context {
	ids, ok := ctx.Value(lineKey{}).(*lineIDs)
	if !ok {
		return ctx
	}
	if ids.ctx != nil {
		ctx = ids.ctx
	}
	if ids.tenant != "" {
		ctx = shared.WithTenant(ctx, ids.tenant)
	}
	return ctx
}

// traced keeps the route's traced context for the request's own line.
func traced(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ids, ok := r.Context().Value(lineKey{}).(*lineIDs); ok {
			ids.ctx = r.Context()
		}
		next.ServeHTTP(w, r)
	})
}

// Continue starts a span under a traceparent that came inside a message, as MCP
// sends it, instead of in a header. The name must hold no record text.
func Continue(ctx context.Context, traceparent, name string) (context.Context, func()) {
	return shared.Continue(ctx, traceparent, name)
}

// SpanValue reports whether s is an identifier, never free text.
func SpanValue(s string) bool { return shared.SpanValue(s) }
