package web

import (
	"cmp"
	"context"
	"crypto/rand"
	"log/slog"
	"net/http"
	"regexp"
	"runtime/debug"
	"strings"
	"time"
)

// observed logs and counts every request. The log has the pattern of a call and
// not its address, because that has what somebody has searched for.
func observed(m *Metrics, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start, ids := time.Now(), idsOf(r)
		r = r.WithContext(context.WithValue(r.Context(), key{}, ids))
		w.Header().Set("X-Request-Id", ids.request)
		out := &recorder{ResponseWriter: w}
		defer func() {
			crash := recover()
			if crash != nil {
				slog.ErrorContext(r.Context(), "the program made a mistake", "error", crash, "stack", string(debug.Stack()))
				out.status = http.StatusInternalServerError
			}
			method, route, known := strings.Cut(r.Pattern, " ")
			if !known {
				method, route = "", "none"
			}
			status, took := cmp.Or(out.status, http.StatusOK), time.Since(start)
			m.count(route, method, status, took)
			slog.InfoContext(r.Context(), "request", "route", route, "method", r.Method, "status", status, "ms", float64(took.Microseconds())/1000)
			if crash != nil {
				panic(http.ErrAbortHandler) // a broken connection says that the answer is not whole
			}
		}()
		next.ServeHTTP(out, r)
	})
}

// recorder remembers the status of an answer.
type recorder struct {
	http.ResponseWriter
	status int
}

func (r *recorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

// ids name a request in the logs of all parts of the shop.
type ids struct{ request, trace string }

type key struct{}

var (
	requestID   = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	traceparent = regexp.MustCompile(`^[0-9a-f]{2}-([0-9a-f]{32})-[0-9a-f]{16}-[0-9a-f]{2}$`)
)

// idsOf returns the ids that the shop has sent. A request without one gets one.
func idsOf(r *http.Request) ids {
	found := ids{request: r.Header.Get("X-Request-Id")}
	if !requestID.MatchString(found.request) {
		found.request = rand.Text()
	}
	if parent := traceparent.FindStringSubmatch(r.Header.Get("Traceparent")); parent != nil {
		found.trace = parent[1]
	}
	return found
}

// Log adds the ids to every line that is written while a request is answered.
type Log struct{ slog.Handler }

// Handle writes a line.
func (l Log) Handle(ctx context.Context, line slog.Record) error {
	ids, _ := ctx.Value(key{}).(ids)
	if ids.request != "" {
		line.AddAttrs(slog.String("request", ids.request))
	}
	if ids.trace != "" {
		line.AddAttrs(slog.String("trace", ids.trace))
	}
	return l.Handler.Handle(ctx, line)
}
