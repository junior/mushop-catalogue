// Package web answers the calls of the shop, with JSON over HTTP.
//
// They are the ones that mushop-api describes for the catalogue in its
// docs/services.md. Only the shop may reach this program, so nobody signs in.
package web

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"

	"github.com/junior/mushop-catalogue/internal/catalogue"
)

// New returns the handler for all calls.
func New(c *catalogue.Catalogue, m *Metrics) http.Handler {
	mux := http.NewServeMux()
	handle := func(pattern string, answer func(http.ResponseWriter, *http.Request) error) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithTimeout(r.Context(), catalogue.Patience)
			defer cancel()
			if err := answer(w, r.WithContext(ctx)); err != nil {
				refuse(w, r, err)
			}
		})
	}
	handle("GET /products", func(w http.ResponseWriter, r *http.Request) error {
		q, err := query(r.URL.Query())
		if err != nil {
			return err
		}
		page, err := c.Search(r.Context(), q)
		if err != nil {
			return err
		}
		return send(w, http.StatusOK, "application/json", page)
	})
	handle("GET /lookup", func(w http.ResponseWriter, r *http.Request) error {
		products, err := c.Lookup(r.Context(), r.URL.Query()["id"])
		if err != nil {
			return err
		}
		return send(w, http.StatusOK, "application/json", map[string]any{"products": products})
	})
	handle("GET /images/{name}", func(w http.ResponseWriter, r *http.Request) error {
		name := r.PathValue("name")
		data, err := c.Picture(r.Context(), name)
		if errors.Is(err, catalogue.ErrNoPicture) {
			return &problem{Status: http.StatusNotFound, Kind: "not-found", Message: "There is no such picture."}
		}
		if err != nil {
			return err
		}
		w.Header().Set("Content-Type", types[strings.ToLower(path.Ext(name))])
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.Write(data)
		return nil
	})
	handle("/", func(w http.ResponseWriter, r *http.Request) error {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			return &problem{Status: http.StatusMethodNotAllowed, Message: "The catalogue only answers questions, so every call is a GET."}
		}
		return &problem{Status: http.StatusNotFound, Message: "There is no such call."}
	})
	return observed(m, mux)
}

// types are the pictures that the shop shows, by the ending of their names.
var types = map[string]string{
	".svg": "image/svg+xml", ".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".webp": "image/webp", ".avif": "image/avif",
}

// query reads what the shop asks for.
func query(v url.Values) (catalogue.Query, error) {
	var wrong error
	number := func(name string) int64 {
		n, err := strconv.ParseInt(cmp.Or(v.Get(name), "0"), 10, 64)
		if err != nil {
			wrong = invalid("The parameter " + name + " has to be a whole number.")
		}
		return n
	}
	q := catalogue.Query{Words: v.Get("q"), Categories: v["category"], Min: number("min"), Limit: number("limit")}
	if v.Get("max") != "" {
		q.Max = new(number("max"))
	}
	if v.Get("limit") != "" && q.Limit < 1 && wrong == nil {
		wrong = invalid("The parameter limit has to be 1 or more.")
	}
	if cursor := v.Get("cursor"); cursor != "" {
		from, err := strconv.ParseInt(cursor, 10, 64)
		if err != nil || from < 0 {
			wrong = invalid("This cursor is not one of ours. Start with the first page.")
		}
		q.From = from
	}
	return q, wrong
}

// problem is a refusal, in the form of RFC 9457. The shop goes by the kind, and
// the message is for a person.
type problem struct {
	Title   string `json:"title"`
	Status  int    `json:"status"`
	Detail  string `json:"detail"`
	Kind    string `json:"kind,omitzero"`
	Message string `json:"message"`
}

func (p *problem) Error() string { return p.Message }

func invalid(message string) error {
	return &problem{Status: http.StatusBadRequest, Kind: "invalid", Message: message}
}

// refuse writes why there is no answer. The shop hears only that the database is
// away, and the log has the reason.
func refuse(w http.ResponseWriter, r *http.Request, err error) {
	p, ok := errors.AsType[*problem](err)
	if !ok {
		p = &problem{Status: http.StatusServiceUnavailable, Kind: "unavailable", Message: "The catalog does not answer. Try again in a moment."}
		w.Header().Set("Retry-After", "5")
		if r.Context().Err() == nil { // that somebody has left says nothing about the database
			slog.WarnContext(r.Context(), "a request failed", "error", err)
		}
	}
	p.Title, p.Detail = http.StatusText(p.Status), p.Message
	send(w, p.Status, "application/problem+json", p)
}

func send(w http.ResponseWriter, status int, kind string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", kind)
	w.WriteHeader(status)
	w.Write(data) // this fails only if the caller is gone
	return nil
}
