package middleware

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"strong-fish-api/internal/utils"
)

// EndpointObserver is called once per completed request with the resolved
// route pattern, status and duration, so metrics are recorded without a second
// middleware re-deriving the same three facts.
type EndpointObserver func(route, method string, status int, duration time.Duration)

// ErrorFunc is an optional hook fired once for every 5xx response, used to raise a
// Discord [ERROR] alert. It carries the request's correlation id and the server
// error's detail (the message the client is NOT shown), so the alert is
// actionable. It runs after the response is written, so it must post
// asynchronously and never block. May be nil (disabled).
type ErrorFunc func(method, route string, status int, cid, detail string)

// ServerErrorReporter is implemented by the response recorder: a handler stashes
// the raw detail of a 5xx on it (writeStoreError), so the [ERROR] alert can carry
// it while the client only ever sees a generic message.
type ServerErrorReporter interface {
	ReportServerError(detail string)
}

// UnmatchedRoute is the metrics' route of the requests no route serves (bots
// trying addresses). Their path is only in the logs and traces: as a label,
// each one would be a new series kept forever, and one that is not UTF-8 made
// the whole metrics page answer 500.
const UnmatchedRoute = "unmatched"

// metricMethod keeps the metrics' methods to the known ones (a client can send
// any word as a method, and each would be a series).
func metricMethod(m string) string {
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions, http.MethodConnect, http.MethodTrace:
		return m
	}
	return "OTHER"
}

// Instrument opens a span for every request, logs one line for it, and reports
// it to observe.
//
// All three use the *resolved* chi route pattern rather than the raw path. The
// span has to be opened before the handler chain runs, when the pattern isn't
// known yet, so it starts named after the path and is renamed once chi has
// settled on a match - otherwise every request for a different program id
// would be its own endpoint, and the metrics would be unaggregatable.
func Instrument(tracer trace.Tracer, logger *slog.Logger, observe EndpointObserver, onError ErrorFunc) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			ctx, span := tracer.Start(r.Context(), r.Method+" "+strings.ToValidUTF8(r.URL.Path, "\uFFFD"), trace.WithSpanKind(trace.SpanKindServer))
			defer span.End()

			recorder := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
			next.ServeHTTP(recorder, r.WithContext(ctx))
			duration := time.Since(start)

			// the raw path is the visitor's: bots send bytes that are not UTF-8
			route, matched := strings.ToValidUTF8(r.URL.Path, "\uFFFD"), false
			if routeCtx := chi.RouteContext(r.Context()); routeCtx != nil {
				if pattern := routeCtx.RoutePattern(); utils.IsNotBlank(pattern) {
					route, matched = pattern, true
				}
			}

			span.SetName(r.Method + " " + route)
			span.SetAttributes(
				attribute.String("http.method", r.Method),
				attribute.String("http.route", route),
				attribute.Int("http.status_code", recorder.status),
			)
			if cid := CIDFromContext(ctx); utils.IsNotBlank(cid) {
				span.SetAttributes(attribute.String("cid", cid))
			}
			if recorder.status >= http.StatusInternalServerError {
				span.SetStatus(codes.Error, http.StatusText(recorder.status))
			}

			logRequest(ctx, logger, r.Method, route, recorder.status, duration)

			if observe != nil {
				label := UnmatchedRoute
				if matched {
					label = route
				}
				observe(label, metricMethod(r.Method), recorder.status, duration)
			}
			if onError != nil && recorder.status >= http.StatusInternalServerError {
				onError(r.Method, route, recorder.status, CIDFromContext(ctx), recorder.serverError)
			}
		})
	}
}

// logRequest writes the access line at a level that matches the outcome, so a
// log search for errors finds the failing requests without having to know the
// status codes.
func logRequest(ctx context.Context, logger *slog.Logger, method, route string, status int, duration time.Duration) {
	level := slog.LevelInfo
	switch {
	case status >= http.StatusInternalServerError:
		level = slog.LevelError
	case status >= http.StatusBadRequest:
		level = slog.LevelWarn
	}
	attrs := []any{
		slog.String("method", method),
		slog.String("route", route),
		slog.Int("status", status),
		slog.Duration("duration", duration),
	}
	if cid := CIDFromContext(ctx); utils.IsNotBlank(cid) {
		attrs = append(attrs, slog.String("cid", cid))
	}
	logger.Log(ctx, level, "http request", attrs...)
}

// statusRecorder remembers the status the handler wrote. net/http offers no
// way to read it back off a ResponseWriter, and a request that never calls
// WriteHeader answered 200.
type statusRecorder struct {
	http.ResponseWriter
	status int
	// serverError is the detail of a 5xx the handler chose not to disclose to
	// the client (set via ReportServerError), surfaced only in the [ERROR] alert.
	serverError string
}

func (r *statusRecorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

// ReportServerError records the undisclosed detail of a 5xx for the alert hook.
func (r *statusRecorder) ReportServerError(detail string) {
	r.serverError = detail
}
