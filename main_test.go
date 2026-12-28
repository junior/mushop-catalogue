package main

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/junior/mushop-catalogue/internal/testdb"
)

// The tests start themselves as the program, to see everything that it writes.
func TestMain(m *testing.M) {
	if os.Getenv("TEST_THE_PROGRAM") != "" {
		main()
		return
	}
	os.Exit(m.Run())
}

type program struct {
	*exec.Cmd
	lines chan string
	said  string // what was read so far
}

func start(t *testing.T, settings ...string) *program {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	p := &program{Cmd: exec.CommandContext(context.WithoutCancel(t.Context()), self), lines: make(chan string)}
	p.Env = append([]string{"TEST_THE_PROGRAM=yes", "MUSHOP_LISTEN=127.0.0.1:0", "MUSHOP_OPS_LISTEN=127.0.0.1:0"}, settings...)
	out, err := p.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	p.Stderr = p.Stdout
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan bool)
	go func() {
		for s := bufio.NewScanner(out); s.Scan(); {
			select {
			case p.lines <- s.Text():
			case <-done:
			}
		}
		close(p.lines)
	}()
	t.Cleanup(func() { close(done); p.Process.Kill(); p.Wait() })
	return p
}

// until reads what the program writes, up to a line that matches.
func (p *program) until(t *testing.T, pattern string) []string {
	t.Helper()
	wanted, limit := regexp.MustCompile(pattern), time.After(20*time.Second)
	for {
		select {
		case line, more := <-p.lines:
			p.said += line + "\n"
			if found := wanted.FindStringSubmatch(line); found != nil {
				return found
			}
			if !more {
				t.Fatalf("the program has ended without %q:\n%s", pattern, p.said)
			}
		case <-limit:
			t.Fatalf("the program does not say %q:\n%s", pattern, p.said)
		}
	}
}

// end reads the rest, and returns how the program has ended.
func (p *program) end() int {
	for line := range p.lines {
		p.said += line + "\n"
	}
	p.Wait()
	return p.ProcessState.ExitCode()
}

func get(t *testing.T, address string) (int, string) {
	t.Helper()
	res, err := http.Get(address)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(body)
}

// The program can start before its database, and it ends when it is told to.
func TestProgram(t *testing.T) {
	server := testdb.New(t)
	name := server[strings.LastIndex(server, "/")+1:] + "_later"
	p := start(t, "MUSHOP_DATABASE="+testdb.With(t, server, func(u *url.URL) { u.Path = "/" + name }))
	found := p.until(t, `"msg":"open","version":"dev","address":"(.+)","health":"(.+)"`)
	shop, ops := "http://"+found[1], "http://"+found[2]
	expect := func(address string, status int, text string) {
		t.Helper()
		if got, body := get(t, address); got != status || !strings.Contains(body, text) {
			t.Errorf("%s: %d %.200s, want %d %s", address, got, body, status, text)
		}
	}
	p.until(t, `"msg":"waiting for the database","error":"PostgreSQL refuses with 3D000, invalid_catalog_name"`)
	expect(ops+"/healthz", 200, "ok")
	expect(ops+"/readyz", 503, "waiting for the database")
	expect(shop+"/products", 503, "unavailable")

	testdb.Exec(t, server, "create database "+name)
	t.Cleanup(func() { testdb.Exec(t, server, "drop database "+name+" with (force)") })
	p.until(t, `"msg":"ready","products":30`)
	expect(ops+"/readyz", 200, "ok")
	expect(shop+"/products?limit=1", 200, `"total":30`)

	// An empty database takes the place of this one.
	testdb.Exec(t, server, "drop database "+name+" with (force)")
	testdb.Exec(t, server, "create database "+name)
	expect(shop+"/lookup", 503, "unavailable")
	p.until(t, `"msg":"the tables were not there`)
	expect(shop+"/lookup?id=MU-111", 200, `"MU-111"`)
	expect(ops+"/metrics", 200, `mushop_requests_total{route="/products",method="GET",status="200"} 1`)
	expect(shop+"/healthz", 404, "") // that port is for the shop only

	p.Process.Signal(syscall.SIGTERM)
	if code := p.end(); code != 0 || !strings.Contains(p.said, `"msg":"closing"`) || strings.Count(p.said, "waiting for the database") != 1 {
		t.Errorf("exit code %d:\n%s", code, p.said)
	}
}

func TestWrongSettings(t *testing.T) {
	good := "MUSHOP_DATABASE=postgres://user@host/name"
	for want, settings := range map[string][]string{
		"MUSHOP_DATABASE is not set":                        nil,
		"MUSHOP_DATABASE must be the address of a database": {"MUSHOP_DATABASE=host:5432"},
		"MUSHOP_DATABASE cannot be used: $PGPORT":           {good, "PGPORT=x"},
		`MUSHOP_DATABASE cannot be used: "connect_timeout"`: {good + "?connect_timeout=x"},
		"MUSHOP_LISTEN: listen tcp: address nowhere":        {good, "MUSHOP_LISTEN=nowhere"},
		"MUSHOP_OPS_LISTEN: listen tcp: ":                   {good, "MUSHOP_OPS_LISTEN=nowhere"},
	} {
		p := start(t, settings...)
		if code := p.end(); code != 1 || !strings.HasPrefix(p.said, "mushop-catalogue: "+want) || strings.Count(p.said, "\n") != 1 {
			t.Errorf("%v: exit code %d, %s", settings, code, p.said)
		}
	}
}

// Whatever goes wrong with a database, nobody finds the password in the log.
func TestPassword(t *testing.T) {
	address := testdb.New(t)
	const secret = "never-show-this"
	for name, change := range map[string]func(*url.URL){
		"a wrong password": func(u *url.URL) { u.User = url.UserPassword(u.User.Username(), secret) },
		"nobody there":     func(u *url.URL) { u.User, u.Host = url.UserPassword("user", secret), "127.0.0.1:1" },
		"no name":          func(u *url.URL) { u.User, u.Host = url.UserPassword("user", secret), "nowhere.invalid" },
		"no encryption":    func(u *url.URL) { u.User, u.RawQuery = url.UserPassword("user", secret), "sslmode=verify-full" },
	} {
		for _, settings := range [][]string{
			{"MUSHOP_DATABASE=" + testdb.With(t, address, change)},
			{"PGPASSWORD=" + secret, "MUSHOP_DATABASE=" + testdb.With(t, address, func(u *url.URL) { change(u); u.User = url.User(u.User.Username()) })},
		} {
			p := start(t, settings...)
			found := p.until(t, `"address":"(.+)","health":"(.+)"`)
			p.until(t, "waiting for the database")
			_, answer := get(t, "http://"+found[1]+"/products")
			_, metrics := get(t, "http://"+found[2]+"/metrics")
			p.Process.Signal(syscall.SIGTERM)
			p.end()
			if all := p.said + answer + metrics; strings.Contains(all, secret) || !strings.Contains(all, "a request failed") {
				t.Errorf("%s: %s", name, all)
			}
		}
	}
}
