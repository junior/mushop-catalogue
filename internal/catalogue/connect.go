package catalogue

import (
	"context"
	"crypto/x509"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"os"
	"regexp"
	"syscall"
	"time"

	"github.com/lib/pq"
)

// Patience is how long the database may take for an answer. The shop waits two
// seconds in all and asks again if the first answer is a refusal, so there should be
// time for two.
const Patience = 800 * time.Millisecond

// connections is how many the program has to the database at most.
const connections = 10

// Open takes the address of a database. What is missing in it, like the password,
// comes from the variables that other programs for PostgreSQL know as well. It
// does not connect yet.
func Open(address string) (*Catalogue, error) {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "postgres" && u.Scheme != "postgresql" ||
		u.Host+u.Query().Get("host") == "" || u.User.Username() == "" || len(u.Path) < 2 {
		return nil, errors.New("must be the address of a database, like postgres://user@host:5432/name")
	}
	config, err := pq.NewConfig(address)
	if err != nil {
		return nil, fmt.Errorf("cannot be used: %s", wrongPart(err))
	}
	if config.SSLMode == "" {
		config.SSLMode = pq.SSLModePrefer // like psql: with encryption, if the database has it
	}
	if config.ApplicationName == "" {
		config.ApplicationName = "mushop-catalogue"
	}
	config.BinaryParameters = true // a question and its values in one go
	c := &Catalogue{config: config, patience: Patience}
	c.db, err = c.connect(c.patience)
	return c, err
}

// connect returns connections on which nobody waits longer than this for an answer.
// The driver alone would wait for a database that hangs, however little time a
// question has.
func (c *Catalogue) connect(patience time.Duration) (*sql.DB, error) {
	connector, err := pq.NewConnectorConfig(c.config)
	if err != nil {
		return nil, fmt.Errorf("cannot be used: %s", wrongPart(err))
	}
	connector.Dialer(dialer(patience))
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(connections)
	db.SetMaxIdleConns(connections)
	db.SetConnMaxIdleTime(time.Minute) // some networks forget a connection that nobody uses
	return db, nil
}

// Connections tells how many connections are at work and how many wait for some.
func (c *Catalogue) Connections() (used, idle int) {
	stats := c.db.Stats()
	return stats.InUse, stats.Idle
}

// Close ends the connections.
func (c *Catalogue) Close() error { return c.db.Close() }

type dialer time.Duration

func (d dialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	c, err := (&net.Dialer{Timeout: time.Duration(d)}).DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	return connection{c, time.Duration(d)}, nil
}

func (d dialer) Dial(network, address string) (net.Conn, error) {
	return d.DialContext(context.Background(), network, address)
}

func (d dialer) DialTimeout(network, address string, _ time.Duration) (net.Conn, error) {
	return d.Dial(network, address)
}

type connection struct {
	net.Conn
	patience time.Duration
}

// Write sends a question, and sets the time for the whole answer.
func (c connection) Write(b []byte) (int, error) {
	if err := c.SetDeadline(time.Now().Add(c.patience)); err != nil {
		return 0, err
	}
	return c.Conn.Write(b)
}

// Read also closes a connection that cannot have encryption. The driver reads a
// single byte then, and it is not an S. It goes on with a new connection and forgets
// this one, which would stay open.
func (c connection) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if len(b) == 1 && b[0] != 'S' {
		c.Close()
	}
	return n, err
}

// failure is for every question that had no answer. The error that it returns can go
// into a log.
func (c *Catalogue) failure(err error) error {
	if err == nil {
		return nil
	}
	c.trouble.Store(true)
	if errors.Is(err, os.ErrDeadlineExceeded) {
		// A connection was silent. (A request that only had no time left has another
		// error.) If the server is gone, the connections that wait for work are dead as
		// well, and each of them would cost somebody the answer.
		c.db.SetMaxIdleConns(-1)
		c.db.SetMaxIdleConns(connections)
	}
	return plain(err)
}

// reason is an error that is safe to show.
type reason string

func (r reason) Error() string { return string(r) }

// plain leaves only the kind of an error. PostgreSQL repeats what somebody has
// searched for, and the driver what stands in the settings.
func plain(err error) error {
	if r, ok := errors.AsType[reason](err); ok {
		return r
	}
	if e, ok := errors.AsType[*pq.Error](err); ok {
		if e.Code.Name() == "query_canceled" { // the driver does that when no time is left
			return reason("the database does not answer in time")
		}
		return reason(fmt.Sprintf("PostgreSQL refuses with %s, %s", e.Code, e.Code.Name()))
	}
	if _, ok := errors.AsType[*fs.PathError](err); ok {
		return reason("a file from the settings, like a certificate, cannot be read")
	}
	if e, ok := errors.AsType[syscall.Errno](err); ok {
		return reason(e.Error()) // like "connection refused"
	}
	if _, ok := errors.AsType[*net.DNSError](err); ok {
		return reason("the name of the database server cannot be looked up")
	}
	if _, ok := errors.AsType[x509.UnknownAuthorityError](err); ok {
		return reason("the certificate of the database server is from an unknown authority")
	}
	if _, ok := errors.AsType[x509.HostnameError](err); ok {
		return reason("the certificate of the database server is for another name")
	}
	if _, ok := errors.AsType[x509.CertificateInvalidError](err); ok {
		return reason("the certificate of the database server is not valid, maybe it has expired")
	}
	switch {
	case errors.Is(err, os.ErrDeadlineExceeded), errors.Is(err, context.DeadlineExceeded):
		return reason("the database does not answer in time")
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return reason("the database has closed the connection")
	case errors.Is(err, pq.ErrSSLNotSupported):
		return reason("the database server offers no encryption")
	case errors.Is(err, pq.ErrSSLKeyHasWorldPermissions):
		return reason("too many may read the file with the key, its mode has to be 0600 or less, or 0640 if root owns it")
	case errors.Is(err, context.Canceled):
		return reason("nobody waits for this answer any more")
	}
	return reason("the connection to the database failed, maybe because of its encryption")
}

var partOf = regexp.MustCompile(`^pq: (?:wrong value for|environment variable) ("[a-z_]+"|\$[A-Z]+)`)

// wrongPart finds out which setting the driver does not like, and leaves out what
// is in it.
func wrongPart(err error) string {
	if found := partOf.FindStringSubmatch(err.Error()); found != nil {
		return found[1] + " has a wrong value or is not supported"
	}
	return "something in it or in the PG variables is wrong"
}
