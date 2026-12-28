// Package testdb makes databases for tests, and stands in the way to them.
package testdb

import (
	"context"
	"crypto/rand"
	"database/sql"
	"net"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lib/pq"
)

// New makes an empty database and returns its address. It ends with the test.
// Tests with a database run at the same time.
//
// MUSHOP_TEST_DATABASE has to be the address of a PostgreSQL server, with a user
// who can make databases. Without it, the test is skipped.
func New(t *testing.T) string {
	t.Helper()
	server := os.Getenv("MUSHOP_TEST_DATABASE")
	if server == "" {
		t.Skip("MUSHOP_TEST_DATABASE is not set")
	}
	t.Parallel()
	name := "test_" + strings.ToLower(rand.Text())
	Exec(t, server, "create database "+name)
	t.Cleanup(func() { Exec(t, server, "drop database "+name+" with (force)") })
	return With(t, server, func(u *url.URL) { u.Path = "/" + name })
}

// With returns an address after a change.
func With(t *testing.T, address string, change func(*url.URL)) string {
	t.Helper()
	u, err := url.Parse(address)
	if err != nil {
		t.Fatal("this is not an address")
	}
	change(u)
	return u.String()
}

// Try runs SQL in a database, like somebody with psql.
func Try(t *testing.T, address, statements string) error {
	t.Helper()
	config, err := pq.NewConfig(address)
	if err != nil {
		t.Fatal(err)
	}
	if config.SSLMode == "" {
		config.SSLMode = pq.SSLModePrefer
	}
	connector, err := pq.NewConnectorConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	db := sql.OpenDB(connector)
	defer db.Close()
	_, err = db.ExecContext(context.WithoutCancel(t.Context()), statements)
	return err
}

// Exec runs SQL that has to work.
func Exec(t *testing.T, address, statements string) {
	t.Helper()
	if err := Try(t, address, statements); err != nil {
		t.Fatalf("%.200s: %v", statements, err)
	}
}

// Relay stands between a program and a database.
type Relay struct {
	Address string // the address of the database, through the relay

	to    string
	mu    sync.Mutex // held as long as nothing goes through
	lines []*line
	slow  atomic.Bool
	delay atomic.Int64
}

// line is a connection of the program, and the one to the database behind it.
type line struct {
	program, database net.Conn
	lost              bool
}

// NewRelay returns a relay in front of the database with this address.
func NewRelay(t *testing.T, address string) *Relay {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &Relay{}
	r.Address = With(t, address, func(u *url.URL) { r.to, u.Host = u.Host, l.Addr().String() })
	t.Cleanup(func() { l.Close(); r.Cut() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go r.join(c)
		}
	}()
	return r
}

func (r *Relay) join(program net.Conn) {
	r.mu.Lock()
	defer r.mu.Unlock()
	database, err := net.Dial("tcp", r.to)
	if err != nil {
		program.Close()
		return
	}
	l := &line{program: program, database: database}
	r.lines = append(r.lines, l)
	go r.pass(l, database, program)
	go r.pass(l, program, database)
}

func (r *Relay) pass(l *line, to, from net.Conn) {
	defer to.Close()
	b := make([]byte, 32<<10)
	for {
		n, err := from.Read(b)
		if from == l.program {
			time.Sleep(time.Duration(r.delay.Load()))
		}
		for rest := b[:n]; len(rest) > 0; {
			size := len(rest)
			if from == l.database && r.slow.Load() {
				time.Sleep(time.Millisecond)
				size = 1
			}
			r.mu.Lock()
			if !l.lost {
				_, err = to.Write(rest[:size])
			}
			r.mu.Unlock()
			if err != nil {
				return
			}
			rest = rest[size:]
		}
		if err != nil {
			return
		}
	}
}

// Hang lets nothing through any more, until the function it returns is called.
func (r *Relay) Hang() (goOn func()) {
	r.mu.Lock()
	return r.mu.Unlock
}

// Far lets every question arrive so much later.
func (r *Relay) Far(delay time.Duration) { r.delay.Store(int64(delay)) }

// Slow lets the answers come in one byte after the other, until the function it
// returns is called.
func (r *Relay) Slow() (goOn func()) {
	r.slow.Store(true)
	return func() { r.slow.Store(false) }
}

// Lose lets nothing through any more on the connections that are there, as if the
// server was gone without a word. New ones work.
func (r *Relay) Lose() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, l := range r.lines {
		l.lost = true
	}
}

// Cut ends all connections. New ones work.
func (r *Relay) Cut() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, l := range r.lines {
		l.program.Close()
		l.database.Close()
	}
	r.lines = nil
}
