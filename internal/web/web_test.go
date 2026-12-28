package web

import (
	"bytes"
	"encoding/json/v2"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/junior/mushop-catalogue/internal/catalogue"
	"github.com/junior/mushop-catalogue/internal/testdb"
)

// logged is what the program has written into its log.
var logged buffer

type buffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *buffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

// with returns the lines that have a word in them.
func (b *buffer) with(word string) (lines []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for line := range strings.Lines(b.b.String()) {
		if strings.Contains(line, word) {
			lines = append(lines, line)
		}
	}
	return lines
}

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(Log{slog.NewJSONHandler(&logged, nil)}))
	os.Exit(m.Run())
}

// start starts the service with the database at an address.
func start(t *testing.T, address string) (*httptest.Server, *catalogue.Catalogue, *Metrics) {
	t.Helper()
	c, err := catalogue.Open(address)
	if err != nil {
		t.Fatal(err)
	}
	m := NewMetrics(c.Connections)
	server := httptest.NewServer(New(c, m))
	t.Cleanup(func() { server.Close(); c.Close() })
	return server, c, m
}

// call sends a call, with headers as pairs of name and value.
func call(t *testing.T, method, address string, headers ...string) (*http.Response, string) {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), method, address, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res, string(body)
}

func TestCalls(t *testing.T) {
	server, c, _ := start(t, testdb.New(t))
	if _, err := c.Prepare(t.Context()); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{ // the status and what is in the answer
		"/products":                   `200 "total":30`,
		"/products?limit=1":           `200 "next":"1"`,
		"/products?limit=1&cursor=29": `200 "total":30}`, // no next one
		"/products?q=soft+brush&category=x&category=Brushes&min=1&max=940": `200 "id":"MU-301"`,
		"/products?max=0":                      `200 {"products":[],"total":0}`,
		"/products?q=%00%ff":                   `200 "total":30`,
		"/products?min=1.5":                    `400 The parameter min has to be a whole number.`,
		"/products?max=x":                      `400 The parameter max has to be a whole number.`,
		"/products?limit=0":                    `400 The parameter limit has to be 1 or more.`,
		"/products?limit=99999999999999999999": `400 The parameter limit has to be a whole number.`,
		"/products?cursor=x":                   `400 This cursor is not one of ours.`,
		"/products?cursor=-1":                  `400 This cursor is not one of ours.`,
		"/lookup?id=MU-111&id=MU-000":          `200 {"products":[{"id":"MU-111",`,
		"/lookup":                              `200 {"products":[]}`,
		"/images/MU-111.svg":                   `200 <svg`,
		"/images/MU-000.svg":                   `404 There is no such picture.`,
		"/images/..%2FMU-111.svg":              `404 There is no such picture.`,
		"/images/":                             `404 There is no such call.`,
		"/products/MU-111":                     `404 There is no such call.`,
		"/":                                    `404 There is no such call.`,
	} {
		res, body := call(t, "GET", server.URL+path)
		status, text, _ := strings.Cut(want, " ")
		if res.Status[:3] != status || !strings.Contains(body, text) {
			t.Errorf("%s: got %s %.300s, want %s", path, res.Status, body, want)
		}
		kind := map[bool]string{true: "application/json", false: "application/problem+json"}[res.StatusCode == 200]
		if strings.HasPrefix(body, "<svg") {
			kind = "image/svg+xml"
		}
		if got := res.Header.Get("Content-Type"); got != kind {
			t.Errorf("%s: the type is %q, want %q", path, got, kind)
		}
	}
	if res, body := call(t, "POST", server.URL+"/products"); res.StatusCode != 405 || res.Header.Get("Allow") != "GET, HEAD" {
		t.Error(res.Status, res.Header, body)
	}
	if res, body := call(t, "HEAD", server.URL+"/images/MU-111.svg"); res.StatusCode != 200 || body != "" {
		t.Error(res.Status, body)
	}
}

// The shop hears that the catalogue is away, and the log says why. What somebody
// has searched for is nowhere.
func TestNoDatabase(t *testing.T) {
	server, _, m := start(t, "postgres://user:hidden-password@127.0.0.1:1/name")
	for path, route := range map[string]string{
		"/products?q=hidden-word&category=hidden-word": "/products", "/lookup": "/lookup", "/lookup?id=hidden-word": "/lookup",
		"/images/hidden-word.svg": "/images/{name}",
	} {
		id := "test-" + strings.Map(func(r rune) rune {
			if strings.ContainsRune("/?=&", r) {
				return '.'
			}
			return r
		}, strings.ReplaceAll(path, "hidden-word", "x"))
		res, body := call(t, "GET", server.URL+path, "X-Request-Id", id, "Traceparent", "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01")
		var p problem
		if err := json.Unmarshal([]byte(body), &p, json.RejectUnknownMembers(true)); err != nil {
			t.Fatal(path, body, err)
		}
		if res.StatusCode != 503 || p.Status != 503 || p.Kind != "unavailable" || p.Message == "" || p.Detail != p.Message || p.Title == "" {
			t.Errorf("%s: %s %s", path, res.Status, body)
		}
		if res.Header.Get("Retry-After") != "5" || res.Header.Get("X-Request-Id") != id {
			t.Errorf("%s: %v", path, res.Header)
		}
		lines := logged.with(`"request":"` + id + `","trace":"0af7651916cd43dd8448eb211c80319c"`)
		if len(lines) != 2 || !strings.Contains(lines[0], `"error":"connection refused"`) || !strings.Contains(lines[1], `"route":"`+route+`","method":"GET","status":503`) {
			t.Errorf("%s: the log has %q", path, lines)
		}
	}
	if lines := logged.with("hidden-"); len(lines) > 0 {
		t.Error("the log shows too much:", lines)
	}
	out := httptest.NewRecorder()
	m.ServeHTTP(out, nil)
	for _, want := range []string{
		"# TYPE mushop_requests_total counter\n",
		`mushop_requests_total{route="/images/{name}",method="GET",status="503"} 1` + "\n",
		`mushop_requests_total{route="/lookup",method="GET",status="503"} 2` + "\n",
		`mushop_request_duration_seconds_bucket{route="/lookup",method="GET",le="+Inf"} 2` + "\n",
		`mushop_request_duration_seconds_count{route="/lookup",method="GET"} 2` + "\n",
		`mushop_database_connections{state="used"} 0` + "\n",
	} {
		if !strings.Contains(out.Body.String(), want) {
			t.Errorf("the metrics have no %q", want)
		}
	}
}

// Whatever happens to the database, nobody waits long, and soon it works again.
func TestPatience(t *testing.T) {
	address := testdb.New(t)
	relay := testdb.NewRelay(t, address)
	server, c, _ := start(t, relay.Address)
	for end := time.Now().Add(20 * time.Second); ; {
		if _, err := c.Prepare(t.Context()); err == nil {
			break
		} else if time.Now().After(end) {
			t.Fatal(err)
		}
	}
	testdb.Exec(t, address, "insert into pictures (name, product, data) values ('large.png', 'MU-111', convert_to(repeat('x', 100000), 'UTF8'))")

	// ask sends requests at the same time, and counts how many have an answer.
	ask := func(requests int) (good int32) {
		var all sync.WaitGroup
		for range requests {
			all.Go(func() {
				start := time.Now()
				res, err := http.Get(server.URL + "/images/large.png")
				if err != nil {
					t.Error(err)
					return
				}
				res.Body.Close()
				if res.StatusCode == 200 {
					atomic.AddInt32(&good, 1)
				}
				if took := time.Since(start); took > 4*time.Second { // it is less than half of that, but not on a busy machine
					t.Error("a request takes", took)
				}
			})
		}
		all.Wait()
		return good
	}
	goOn := relay.Slow()
	if good := ask(100); good > 0 {
		t.Error(good, "requests got an answer that takes much longer")
	}
	goOn()
	goOn = relay.Hang()
	if good := ask(100); good > 0 {
		t.Error(good, "requests got an answer from nobody")
	}
	goOn()

	// The server is gone, and another one is there.
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(time.Millisecond) {
		used, idle := c.Connections()
		if used == 0 && idle >= 5 {
			break
		}
		if time.Now().After(end) {
			t.Fatal(used, "connections are at work, and", idle, "are not")
		}
		if used == 0 {
			ask(20)
		}
	}
	relay.Lose()
	if ask(1)+ask(1)+ask(1) == 0 {
		t.Error("the old connections still cost answers")
	}
}

// An id in a wrong form is not repeated, and a request without one gets one.
func TestIDs(t *testing.T) {
	server, _, _ := start(t, "postgres://user@127.0.0.1:1/name")
	for _, id := range []string{"", "a b", `"`, strings.Repeat("a", 65)} {
		res, _ := call(t, "GET", server.URL+"/none", "X-Request-Id", id)
		if got := res.Header.Get("X-Request-Id"); got == id || len(got) != 26 {
			t.Errorf("%q becomes %q", id, got)
		}
	}
}

// A mistake of the program ends one request, not the program.
func TestCrash(t *testing.T) {
	m := NewMetrics(func() (int, int) { return 0, 0 })
	server := httptest.NewServer(observed(m, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "half of it")
		panic("test-crash")
	})))
	defer server.Close()
	res, err := http.Get(server.URL)
	if err == nil {
		_, err = io.ReadAll(res.Body)
		res.Body.Close()
	}
	if err == nil {
		t.Error("the answer looks whole")
	}
	server.Close() // waits until the request has ended
	if lines := logged.with("test-crash"); len(lines) != 1 || !strings.Contains(lines[0], `"level":"ERROR"`) {
		t.Error(lines)
	}
	if len(m.requests) != 1 || m.requests[`route="none",method="",status="500"`] != 1 {
		t.Error(m.requests)
	}
}
