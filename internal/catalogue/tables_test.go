package catalogue

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/junior/mushop-catalogue/internal/testdb"
)

func TestPrepare(t *testing.T) {
	c, address := open(t)

	// From now on, the products are in the hands of whoever runs the shop.
	testdb.Exec(t, address, "delete from products where id <> 'MU-111'; update products set price = 1")
	if n, err := c.Prepare(t.Context()); n != 1 || err != nil {
		t.Error(n, "products", err)
	}
	if got, err := c.Search(t.Context(), Query{}); err != nil || got.Total != 1 || got.Products[0].Price != 1 {
		t.Error(got, err)
	}
	testdb.Exec(t, address, "delete from products")
	if n, err := c.Prepare(t.Context()); n != 0 || err != nil {
		t.Error(n, "products", err)
	}

	// A later version of this program may have been here.
	testdb.Exec(t, address, "update catalogue_layout set version = 2; alter table products add column more text; alter table pictures add column more text")
	if _, err := c.Prepare(t.Context()); err != nil {
		t.Error(err)
	}
}

// Once the tables are there, nobody has to be allowed to change them.
func TestReader(t *testing.T) {
	address := testdb.New(t)
	reader := "reader_" + strings.TrimPrefix(address[strings.LastIndex(address, "/")+1:], "test_")
	testdb.Exec(t, address, "create role "+reader+" login password 'reader'")
	t.Cleanup(func() { testdb.Exec(t, address, "drop owned by "+reader+"; drop role "+reader) })
	c := connect(t, testdb.With(t, address, func(u *url.URL) { u.User = url.UserPassword(reader, "reader") }))
	nowhere := connect(t, testdb.With(t, address, func(u *url.URL) { u.RawQuery = "search_path=nowhere" }))
	for name, c := range map[string]*Catalogue{"without tables": c, "without a schema": nowhere} {
		if _, err := c.Prepare(t.Context()); err == nil || !strings.Contains(err.Error(), "finds no tables") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := connect(t, address).Prepare(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Prepare(t.Context()); err == nil || !strings.Contains(err.Error(), "insufficient_privilege") {
		t.Error("without a right to read:", err)
	}
	testdb.Exec(t, address, "grant select on all tables in schema public to "+reader)
	if n, err := c.Prepare(t.Context()); n != 30 || err != nil {
		t.Error(n, "products", err)
	}
	if _, err := c.Picture(t.Context(), "MU-111.svg"); err != nil {
		t.Error(err)
	}
}

// With another encoding, one wrong letter in a product could end every list.
func TestEncoding(t *testing.T) {
	address := testdb.New(t)
	name := address[strings.LastIndex(address, "/")+1:] + "_ascii"
	testdb.Exec(t, address, "create database "+name+" encoding 'SQL_ASCII' locale 'C' template template0")
	t.Cleanup(func() { testdb.Exec(t, address, "drop database "+name+" with (force)") })
	c := connect(t, testdb.With(t, address, func(u *url.URL) { u.Path = "/" + name }))
	if _, err := c.Prepare(t.Context()); err == nil || !strings.Contains(err.Error(), "SQL_ASCII") {
		t.Error(err)
	}
}

// Only one copy makes the tables, and none of them sees half of the products.
func TestManyCopies(t *testing.T) {
	address := testdb.New(t)
	var all sync.WaitGroup
	for range 8 {
		c := connect(t, address)
		all.Go(func() {
			for {
				n, err := c.Prepare(t.Context())
				if err == nil {
					if n != 30 {
						t.Error(n, "products")
					}
					return
				}
				if !strings.Contains(err.Error(), "another copy") {
					t.Error(err)
					return
				}
			}
		})
	}
	all.Wait()
}

// nobody is a database that is not there. It notes when somebody asks for it. The
// tenth answer is another one.
type nobody []time.Time

func (n *nobody) Connect(context.Context) (driver.Conn, error) {
	*n = append(*n, time.Now())
	if len(*n) == 10 {
		return nil, syscall.EHOSTUNREACH
	}
	return nil, syscall.ECONNREFUSED
}

func (*nobody) Driver() driver.Driver { return nil }

// The database can be away for a long time. The program never gives up, but it says
// only what is new, and does not ask all the time. After something new, it asks soon.
func TestKeepReady(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // here an hour is over at once
		var asked nobody
		c := &Catalogue{db: sql.OpenDB(&asked), patience: Patience}
		defer c.Close()
		ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
		defer cancel()
		reports := 0
		c.KeepReady(ctx, func(int64, error) { reports++ })
		if len(asked) < 600 || len(asked) > 800 || reports != 3 {
			t.Fatalf("in an hour, it asks %d times and says so %d times", len(asked), reports)
		}
		if soon := asked[10].Sub(asked[9]); soon != time.Second {
			t.Errorf("after another answer, it waits %v", soon)
		}
	})
}
