// Package catalogue has the products of the shop, in a PostgreSQL database.
//
// It only reads them. Whoever runs the shop changes them in the database, and the
// next question gets the new ones.
//
// The errors of this package never repeat what somebody has searched for or what
// stands in the settings, so they can go into a log.
package catalogue

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/lib/pq"
)

// Product is something that the shop sells. The JSON names are those of the
// contract that the shop has with its services.
type Product struct {
	ID          string   `json:"id"`
	Brand       string   `json:"brand"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Price       int64    `json:"price"` // in cents
	Stock       int64    `json:"stock"` // 0 is sold out
	Categories  []string `json:"categories"`
	Images      []string `json:"images"` // names for Picture, the first one is the main picture
	Weight      string   `json:"weight,omitzero"`
	Size        string   `json:"size,omitzero"`
	Colors      string   `json:"colors,omitzero"`
}

// Query says which products are wanted. Its zero value means all of them.
type Query struct {
	Words      string
	Categories []string // products in any of them
	Min        int64
	Max        *int64 // nil is no limit
	Limit      int64  // 0 is as many as a page has
	From       int64  // how many products come before this page
}

// Page is a part of a list of products.
type Page struct {
	Products []Product `json:"products"`
	Next     string    `json:"next,omitzero"` // the cursor for the next page, empty on the last one
	Total    int64     `json:"total"`         // how many products match on all pages
}

// pageSize is how many products a page has at most. The shop reads 4 MB, and so
// many of the largest products that the tables take are a little less.
const pageSize = 200

// The products of a page are chosen first, because a page far behind would
// otherwise be slow: the database would put together all products before it.
const (
	search = `select ` + columns + `, total
		from (
			select id, count(*) over () total,
				case when numnode(wanted) = 0 then 0 else ts_rank(words, wanted) end rank
			from products, to_tsquery('english', $1) wanted
			where (numnode(wanted) = 0 or words @@ wanted)
			and (cardinality($2::text[]) = 0
				or exists (select from unnest(categories) a, unnest($2::text[]) b where lower(a) = lower(b)))
			and price >= $3::bigint and ($4::bigint is null or price <= $4::bigint)
			order by rank desc, place, id
			limit $5 offset $6
		) found join products using (id)
		order by rank desc, place, id`

	lookup = `select ` + columns + `, 0 from products where id = any($1) order by place, id`

	columns = `id, brand, title, description, price, stock, categories,
		array(select name from pictures where product = products.id order by place, name limit 10),
		weight, size, colors`

	picture = `select data from pictures where name = $1`
)

// Catalogue is the products in a database.
type Catalogue struct {
	db       *sql.DB
	config   pq.Config
	patience time.Duration
	trouble  atomic.Bool // whether a question had no answer since the last look at the database
}

// Search returns the products that match, the best match first.
func (c *Catalogue) Search(ctx context.Context, q Query) (Page, error) {
	limit := int64(pageSize)
	if q.Limit > 0 {
		limit = min(q.Limit, limit)
	}
	page, err := c.ask(ctx, search, toQuery(q.Words), pq.Array(clean(q.Categories)), q.Min, q.Max, limit, q.From)
	switch next := q.From + int64(len(page.Products)); {
	case err != nil:
		return Page{}, c.failure(err)
	case next < page.Total:
		page.Next = strconv.FormatInt(next, 10)
	case len(page.Products) == 0 && q.From > 0: // behind the last one, where no row says how many there are
		q.From, q.Limit = 0, 1
		all, err := c.Search(ctx, q)
		return Page{Products: page.Products, Total: all.Total}, err
	}
	return page, nil
}

// Lookup returns the products with these ids. An id that does not exist is left
// out. Without any ids it asks the database all the same, because this is how the
// shop finds out whether the catalogue works.
func (c *Catalogue) Lookup(ctx context.Context, ids []string) ([]Product, error) {
	page, err := c.ask(ctx, lookup, pq.Array(clean(ids)))
	return page.Products, c.failure(err)
}

func (c *Catalogue) ask(ctx context.Context, query string, args ...any) (Page, error) {
	page := Page{Products: []Product{}}
	rows, err := c.db.QueryContext(ctx, query, args...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var p Product
		if err := rows.Scan(&p.ID, &p.Brand, &p.Title, &p.Description, &p.Price, &p.Stock, pq.Array(&p.Categories),
			pq.Array(&p.Images), &p.Weight, &p.Size, &p.Colors, &page.Total); err != nil {
			return page, err
		}
		page.Products = append(page.Products, p)
	}
	return page, rows.Err()
}

// clean replaces what PostgreSQL does not take as text. Nothing in the tables has
// such a name.
func clean(names []string) []string {
	list := []string{} // for the driver, an empty list is not the same as none
	for _, name := range names {
		list = append(list, strings.ReplaceAll(strings.ToValidUTF8(name, "\uFFFD"), "\x00", "\uFFFD"))
	}
	return list
}

// ErrNoPicture says that there is no picture with this name.
var ErrNoPicture = errors.New("there is no such picture")

var pictureName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// Picture returns a picture.
func (c *Catalogue) Picture(ctx context.Context, name string) (data []byte, err error) {
	if !pictureName.MatchString(name) {
		return nil, ErrNoPicture
	}
	err = c.db.QueryRowContext(ctx, picture, name).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoPicture
	}
	return data, c.failure(err)
}
