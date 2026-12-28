package catalogue

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/junior/mushop-catalogue/internal/testdb"
	"github.com/lib/pq"
)

const secret = "do-not-show"

func TestOpen(t *testing.T) {
	for _, address := range []string{
		"", secret, "localhost:5432", "http://user@host/name", "postgres://", "postgres://user@host", "postgres://user@host/", "postgres://host/name",
		"postgres:///name", "postgres://user@/name", "postgres://user:" + secret + "@ho st/name", "postgres://user:a#" + secret + "@host/name",
		"postgres://user@host:" + secret + "/name", "postgres://user@host/name?sslmode=" + secret, "postgres://user@host/name?connect_timeout=" + secret,
		"postgres://user@host/name?sslrootcert=system&sslmode=require", "postgres://user@host/name?service=" + secret, "host=host user=user password=" + secret,
	} {
		if c, err := Open(address); err == nil {
			t.Errorf("%q is accepted as %+v", address, c.config)
		} else if strings.Contains(err.Error(), secret) {
			t.Errorf("%q shows what is in the settings: %v", address, err)
		}
	}
	for _, name := range []string{"PGPORT", "PGSSLMODE", "PGHOSTADDR", "PGREALM"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, secret)
			if _, err := Open("postgres://user@host/name"); err == nil || strings.Contains(err.Error(), secret) || !strings.Contains(err.Error(), "$"+name) {
				t.Error(err)
			}
		})
	}
	t.Setenv("PGSERVICEFILE", secret)
	if _, err := Open("postgres://user@host/name?service=mine"); err == nil || strings.Contains(err.Error(), secret) {
		t.Error(err)
	}
	t.Setenv("PGPASSWORD", secret)
	for address, want := range map[string]string{
		"postgres://user@host/name":                              "user host 5432 name prefer",
		"postgresql://user@host:6432/name?sslmode=verify-full":   "user host 6432 name verify-full",
		"postgres://user@host/name?sslrootcert=system":           "user host 5432 name verify-full",
		"postgres://user@/name?host=/run/postgresql":             "user /run/postgresql 5432 name disable",
		"postgres://user@host/name?application_name=mine&port=1": "user host 1 name prefer",
	} {
		c, err := Open(address)
		if err != nil {
			t.Errorf("%s: %v", address, err)
			continue
		}
		got := c.config
		if s := strings.Join([]string{got.User, got.Host, fmt.Sprint(got.Port), got.Database, string(got.SSLMode)}, " "); s != want || got.Password != secret {
			t.Errorf("%s: got %s, want %s", address, s, want)
		}
	}
}

// Whatever goes wrong, a request ends in time, and once the database is back, the
// next one works.
func TestDatabaseAway(t *testing.T) {
	_, address := open(t)
	relay := testdb.NewRelay(t, address)
	c := connect(t, relay.Address)

	// ask sends many questions at once, more than there are connections.
	ask := func(when string, works bool) {
		t.Helper()
		var all sync.WaitGroup
		for range 3 * connections {
			all.Go(func() {
				ctx, cancel := context.WithTimeout(t.Context(), patience)
				defer cancel()
				start := time.Now()
				page, err := c.Search(ctx, Query{Limit: 1})
				if took := time.Since(start); took > 2*patience {
					t.Errorf("%s: a question takes %v", when, took)
				}
				if works && (err != nil || page.Total != 30) || !works && err == nil {
					t.Errorf("%s: %d products, %v", when, page.Total, err)
				}
			})
		}
		time.Sleep(patience / 10)
		if used, idle := c.Connections(); used+idle > connections {
			t.Errorf("%s: %d connections", when, used+idle)
		}
		all.Wait()
	}
	// settle waits for connections that are still being made.
	settle := func() {
		t.Helper()
		for end := time.Now().Add(5 * patience); ; time.Sleep(time.Millisecond) {
			used, idle := c.Connections()
			if used == 0 && idle > 0 && idle <= connections {
				return
			}
			if time.Now().After(end) {
				t.Fatal(used, "connections are at work and", idle, "are not")
			}
		}
	}
	ask("at first", true)
	goOn := relay.Hang()
	ask("while the database hangs", false)
	goOn()
	ask("after that", true)
	settle()
	relay.Cut()
	ask("after the connections were cut", true)
	settle()
	testdb.Exec(t, address, "select pg_terminate_backend(pid) from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid()")
	ask("after a restart of the database", true)

	// Somebody leaves in the middle of an answer. The next one is another answer, and
	// not the rest of this one.
	goOn = relay.Slow()
	ctx, cancel := context.WithTimeout(t.Context(), patience/10)
	defer cancel()
	if page, err := c.Search(ctx, Query{}); err == nil {
		t.Error("half an answer looks like a whole one with", len(page.Products), "products")
	}
	goOn()
	ask("after somebody has left", true)
	settle()
}

// A request can wait so long for its turn that no time is left. That says nothing
// about the connections, so they stay.
func TestNoTimeLeft(t *testing.T) {
	c, _ := open(t)
	ctx, cancel := context.WithTimeout(t.Context(), 0)
	defer cancel()
	if _, err := c.Lookup(ctx, nil); err == nil {
		t.Error("an answer without any time")
	}
	if _, idle := c.Connections(); idle != 1 {
		t.Error(idle, "connections are left")
	}
}

// A new connection needs several answers, one after the other. If a request has no
// time for them, because the database is far away, the program never says that it
// is ready.
func TestFarAway(t *testing.T) {
	_, address := open(t)
	relay := testdb.NewRelay(t, address)
	relay.Far(Patience * 2 / 3) // time for one answer, but not for two
	c, err := Open(relay.Address)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if n, err := c.Prepare(t.Context()); err == nil {
		t.Error("ready, with", n, "products")
	}
}

// If the database has no encryption, the driver makes a second connection. The
// first one ends then.
func TestNoEncryption(t *testing.T) {
	defer debug.SetGCPercent(debug.SetGCPercent(-1)) // it closes what is forgotten, but only some time
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	l.(*net.TCPListener).SetDeadline(time.Now().Add(5 * patience))
	c := connect(t, "postgres://user:password@"+l.Addr().String()+"/name")
	go c.Lookup(t.Context(), nil)
	first, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	io.ReadFull(first, make([]byte, 8)) // the question whether it can encrypt
	first.Write([]byte("N"))
	second, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	first.SetReadDeadline(time.Now().Add(patience))
	if _, err := first.Read(make([]byte, 1)); err != io.EOF {
		t.Error("the first connection stays open:", err)
	}
}

// certificate makes one for 127.0.0.1 that nobody has signed, and returns its file.
func certificate(t *testing.T, end time.Time) (tls.Certificate, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: end, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, c, c, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "root.crt")
	if err := os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, 0o644); err != nil { // whatever this machine gives to new files
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, file
}

// With verify-full, the program talks to the right server only, and the log says
// what is wrong with another one.
func TestCertificates(t *testing.T) {
	good, root := certificate(t, time.Now().Add(time.Hour))
	old, oldRoot := certificate(t, time.Now().Add(-time.Hour))
	serve := func(c tls.Certificate) string { // it ends after the first encrypted message
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		go func() {
			for {
				conn, err := l.Accept()
				if err != nil {
					return
				}
				io.ReadFull(conn, make([]byte, 8)) // the question whether it can encrypt
				conn.Write([]byte("S"))
				tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{c}}).Read(make([]byte, 1024))
				conn.Close()
			}
		}()
		_, port, _ := net.SplitHostPort(l.Addr().String())
		return port
	}
	port, oldPort := serve(good), serve(old)
	for address, want := range map[string]string{
		"127.0.0.1:" + port + "/name?sslmode=verify-full":                                     "unknown authority",
		"localhost:" + port + "/name?sslmode=verify-full&sslrootcert=" + root:                 "another name",
		"127.0.0.1:" + oldPort + "/name?sslmode=verify-full&sslrootcert=" + oldRoot:           "expired",
		"127.0.0.1:" + port + "/name?sslmode=verify-full&sslcert=" + root + "&sslkey=" + root: "too many may read",
		"127.0.0.1:" + port + "/name?sslmode=verify-full&sslrootcert=" + root:                 "closed the connection", // so it was the right one
		"127.0.0.1:" + port + "/name":                                                         "closed the connection", // it takes any
	} {
		c, err := Open("postgres://user:password@" + address)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Lookup(t.Context(), nil); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", address, err)
		}
	}
}

// The log says why there is no answer, but nothing that somebody has typed.
func TestErrors(t *testing.T) {
	address := testdb.New(t)
	for name, test := range map[string]struct {
		change func(*url.URL)
		want   string
	}{
		"nobody there":      {func(u *url.URL) { u.Host = "127.0.0.1:1" }, "connection refused"},
		"no such server":    {func(u *url.URL) { u.Host = "nowhere.invalid" }, "the name of the database server cannot be looked up"},
		"no such database":  {func(u *url.URL) { u.Path = "/" + secret }, "invalid_catalog_name"},
		"no such user":      {func(u *url.URL) { u.User = url.UserPassword("nobody", secret) }, "28"}, // the code depends on the way to sign in
		"no tables":         {func(*url.URL) {}, "undefined_table"},
		"no encryption":     {func(u *url.URL) { u.RawQuery = "sslmode=verify-full" }, "offers no encryption"},
		"no such file":      {func(u *url.URL) { u.RawQuery = "sslmode=verify-full&sslrootcert=/" + secret }, "a file from the settings"},
		"an unknown option": {func(u *url.URL) { u.RawQuery = secret + "=1" }, "undefined_object"},
	} {
		c := connect(t, testdb.With(t, address, test.change))
		ctx, cancel := context.WithTimeout(t.Context(), 5*patience)
		_, err := c.Search(ctx, Query{Words: secret, Categories: []string{secret}})
		cancel()
		if err == nil || strings.Contains(err.Error(), secret) || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// When no time is left, the driver cancels the question, and PostgreSQL may be
	// quick enough to say so. That is the same trouble, so it has the same name.
	if late, canceled := plain(context.DeadlineExceeded), plain(&pq.Error{Code: "57014"}); late != canceled {
		t.Errorf("%q, but %q", late, canceled)
	}
}
