package catalogue

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json/v2"
	"fmt"
	"log/slog"
	"time"

	"github.com/lib/pq"
)

//go:embed tables.sql sample
var files embed.FS

// KeepReady prepares the database, and tries until that works. It never gives up,
// because in many places the database starts at the same time as this program. It
// does so again when a question had no answer, because the database may have come
// back empty.
//
// It reports only what has changed. As long as nothing does, it waits a little longer
// from try to try, up to five seconds, because PostgreSQL may write every one into its
// log.
func (c *Catalogue) KeepReady(ctx context.Context, report func(products int64, err error)) {
	c.trouble.Store(true)
	for last, wait := "nothing yet", time.Second; ctx.Err() == nil; time.Sleep(wait) {
		if !c.trouble.Swap(false) {
			wait = time.Second
			continue
		}
		wait = min(wait+wait/10, 5*time.Second)
		products, err := c.Prepare(ctx)
		if now := fmt.Sprint(err); now != last && ctx.Err() == nil {
			last, wait = now, time.Second
			report(products, err)
		}
	}
}

// tablesThere asks for the tables. If there are none, that is no error, so PostgreSQL
// writes nothing into its log.
const tablesThere = `select to_regclass('catalogue_layout') is not null`

// Prepare finds out whether the catalogue can work, and how many products it has.
//
// In an empty database it makes the tables and puts the sample products in. It
// never does that again, also if somebody deletes all products. So from then on,
// a user of the database who can only read is enough.
//
// A connection and the first answer may take no longer than for a request. A
// database that is too far away for that does not become ready.
func (c *Catalogue) Prepare(ctx context.Context) (products int64, err error) {
	short, cancel := context.WithTimeout(ctx, c.patience)
	defer cancel()
	var there bool
	err = c.db.QueryRowContext(short, tablesThere).Scan(&there)
	if err == nil && !there {
		err = c.create(ctx)
	}
	if err != nil {
		return 0, c.failure(err)
	}
	page, err := c.Search(ctx, Query{Limit: 1})
	return page.Total, err
}

// create makes the tables with everything in them, or nothing at all.
func (c *Catalogue) create(ctx context.Context) error {
	db, err := c.connect(time.Minute) // a slow disk needs more time for this than for a question
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var may, first, there bool
	var encoding string
	if err := tx.QueryRowContext(ctx, `select getdatabaseencoding(), coalesce(has_schema_privilege(current_schema(), 'create'), false),
		pg_try_advisory_xact_lock(hashtext('mushop-catalogue'))`).Scan(&encoding, &may, &first); err != nil {
		return err
	}
	switch {
	case encoding != "UTF8":
		return reason("the encoding of the database is " + encoding + ", and it has to be UTF8")
	case !may:
		return reason("this user finds no tables, and no schema where it may make them")
	case !first: // several copies of the program can start in the same moment
		return reason("another copy of the program makes the tables")
	}
	if err := tx.QueryRowContext(ctx, tablesThere).Scan(&there); err != nil || there {
		return err
	}
	tables, err := files.ReadFile("tables.sql")
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, string(tables)); err != nil {
		return err
	}
	if err := fill(ctx, tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	slog.InfoContext(ctx, "the tables were not there, now they are, with the sample products")
	return nil
}

// fill puts the sample products in.
func fill(ctx context.Context, tx *sql.Tx) error {
	data, err := files.ReadFile("sample/products.json")
	if err != nil {
		return err
	}
	var products []Product
	if err := json.Unmarshal(data, &products); err != nil {
		return err
	}
	for _, p := range products {
		if _, err := tx.ExecContext(ctx, `insert into products
			(id, brand, title, description, price, stock, categories, weight, size, colors)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
			p.ID, p.Brand, p.Title, p.Description, p.Price, p.Stock, pq.Array(p.Categories), p.Weight, p.Size, p.Colors); err != nil {
			return err
		}
		for _, name := range p.Images {
			drawing, err := files.ReadFile("sample/images/" + name)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `insert into pictures (name, product, data) values ($1, $2, $3)`, name, p.ID, drawing); err != nil {
				return err
			}
		}
	}
	return nil
}
