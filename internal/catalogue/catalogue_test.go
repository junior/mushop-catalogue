package catalogue

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/junior/mushop-catalogue/internal/testdb"
)

// open returns a catalogue that is ready, and the address of its database.
func open(t *testing.T) (*Catalogue, string) {
	t.Helper()
	address := testdb.New(t)
	c := connect(t, address)
	if n, err := c.Prepare(t.Context()); err != nil || n != 30 {
		t.Fatalf("%d products, %v", n, err)
	}
	return c, address
}

// patience is longer than the one of the program, so that a busy machine does not
// look like a mistake.
const patience = 3 * time.Second

func connect(t *testing.T, address string) *Catalogue {
	t.Helper()
	c, err := Open(address)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	c.patience = patience
	if c.db, err = c.connect(patience); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func (p Page) ids() (ids []string) {
	for _, product := range p.Products {
		ids = append(ids, product.ID)
	}
	return ids
}

func TestSearch(t *testing.T) {
	c, _ := open(t)
	all, err := c.Search(t.Context(), Query{})
	if err != nil || len(all.Products) != 30 || all.Next != "" {
		t.Fatal(len(all.Products), all.Next, err)
	}
	for words, want := range map[string]string{ // the products that come first, and how many there are
		"brush":                           "MU-301 MU-302 MU-322 of 3",
		"Brushes!":                        "MU-301 MU-302 MU-322 of 3",
		"something soft for long hair":    "MU-302 MU-301 of 5",
		"I need a mat for the litter box": "MU-132 MU-131 MU-121 of 7",
		"the cat's cats":                  "MU-141 of 30",
		"":                                "MU-141 of 30",
		"mu-111":                          "MU-111 of 1",
		"MU 111":                          "MU-111 of 30",
		"111":                             "MU-111 of 1",
		"feeding":                         "MU-141 of 1",
		"dry":                             "MU-221 MU-202 MU-201 of 5",
		"unicorn":                         " of 0",
	} {
		got, err := c.Search(t.Context(), Query{Words: words})
		first, count, _ := strings.Cut(want, " of ")
		ids := strings.Join(got.ids(), " ")
		if err != nil || !strings.HasPrefix(ids, first) || fmt.Sprint(got.Total) != count || len(got.Products) != int(got.Total) {
			t.Errorf("%q finds %d products, %s, %v, want %s", words, got.Total, ids, err, want)
		}
	}
}

// Whatever stands between two words of a title, each of them is found.
func TestSigns(t *testing.T) {
	c, address := open(t)
	const signs = "-._/@+~<>,;:!?()[]{}&%#*|=^$\"\\"
	for i, sign := range signs {
		testdb.Exec(t, address, fmt.Sprintf("insert into products (id, title, price) values ('Z%d', $$Zig%[2]cZag%[2]c7$$, 1)", i, sign))
	}
	testdb.Exec(t, address, "insert into products (id, title, price) values ('T', 'Zig <Zag> 7', 1), "+ // PostgreSQL knows tags
		"('A1', 'L''Oreal', 1), ('A2', 'L\u2019Oreal''s', 1), ('A3', 'L`Oreal', 1), ('A4', 'L\u00b4Oreal', 1), ('A5', 'LOreal', 1)")
	for words, want := range map[string]int{
		"zig": len(signs) + 1, "zag": len(signs) + 1, "7": len(signs) + 1,
		"loreal": 5, "L'Oreal": 5, "l\u2019oreal": 5, "l`oreal": 5, "l\u00b4oreal's": 5,
	} {
		if got, err := c.Search(t.Context(), Query{Words: words}); err != nil || int(got.Total) != want {
			t.Errorf("%q finds %v, %v, want %d", words, got.ids(), err, want)
		}
	}
}

func TestFilters(t *testing.T) {
	c, _ := open(t)
	number := func(n int64) *int64 { return &n }
	for name, test := range map[string]struct {
		q    Query
		want func(Product) bool
	}{
		"a category in any case": {Query{Categories: []string{"bRUSHES"}}, func(p Product) bool { return slices.Contains(p.Categories, "Brushes") }},
		"two categories": {Query{Categories: []string{"Brushes", "wet food", "none"}}, func(p Product) bool {
			return slices.Contains(p.Categories, "Brushes") || slices.Contains(p.Categories, "Wet Food")
		}},
		"no such category":  {Query{Categories: []string{"none"}}, func(Product) bool { return false }},
		"from a price on":   {Query{Min: 9_40}, func(p Product) bool { return p.Price >= 9_40 }},
		"up to a price":     {Query{Max: number(9_40)}, func(p Product) bool { return p.Price <= 9_40 }},
		"for nothing":       {Query{Max: number(0)}, func(p Product) bool { return false }},
		"all of it at once": {Query{Words: "soft", Categories: []string{"Brushes"}, Min: 1, Max: number(1 << 60)}, func(p Product) bool { return p.ID == "MU-301" }},
	} {
		all, err := c.Search(t.Context(), Query{})
		if err != nil {
			t.Fatal(err)
		}
		want := slices.DeleteFunc(all.Products, func(p Product) bool { return !test.want(p) })
		got, err := c.Search(t.Context(), test.q)
		if err != nil || !slices.Equal(got.ids(), Page{Products: want}.ids()) || int(got.Total) != len(want) {
			t.Errorf("%s: %v of %d, %v, want %v", name, got.ids(), got.Total, err, Page{Products: want}.ids())
		}
	}
}

// Every product is on one page only, also if a search likes many of them equally.
func TestPages(t *testing.T) {
	c, address := open(t)
	testdb.Exec(t, address, "update products set place = 7")
	for _, words := range []string{"", "food", "mu"} {
		all, err := c.Search(t.Context(), Query{Words: words})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		q := Query{Words: words, Limit: 3}
		for {
			page, err := c.Search(t.Context(), q)
			if err != nil || page.Total != all.Total || len(page.Products) > 3 {
				t.Fatal(len(page.Products), page.Total, err)
			}
			got = append(got, page.ids()...)
			if page.Next == "" {
				break
			}
			if _, err := fmt.Sscan(page.Next, &q.From); err != nil {
				t.Fatal(err)
			}
		}
		if !slices.Equal(got, all.ids()) {
			t.Errorf("%q: the pages have %v, want %v", words, got, all.ids())
		}
	}
	for _, from := range []int64{30, 31, 1<<63 - 1} {
		if page, err := c.Search(t.Context(), Query{From: from}); err != nil || len(page.Products) > 0 || page.Next != "" || page.Total != 30 {
			t.Errorf("from %d: %v", from, page)
		}
	}
}

func TestLookup(t *testing.T) {
	c, _ := open(t)
	got, err := c.Lookup(t.Context(), []string{"MU-302", "none", "MU-111", "MU-302"})
	if err != nil || !slices.Equal(Page{Products: got}.ids(), []string{"MU-111", "MU-302"}) {
		t.Fatal(got, err)
	}
	if got, err = c.Lookup(t.Context(), nil); err != nil || got == nil || len(got) > 0 {
		t.Error(got, err)
	}
	c.Close()
	if _, err = c.Lookup(t.Context(), nil); err == nil {
		t.Error("without an id it says nothing about the database")
	}
}

func TestPicture(t *testing.T) {
	c, address := open(t)
	if data, err := c.Picture(t.Context(), "MU-111.svg"); err != nil || !strings.HasPrefix(string(data), "<svg") {
		t.Errorf("%.20q %v", data, err)
	}
	for _, name := range []string{"", "MU-000.svg", "mu-111.svg", "../MU-111.svg", "\x00.svg", "\xff.svg"} {
		if _, err := c.Picture(t.Context(), name); !errors.Is(err, ErrNoPicture) {
			t.Errorf("%q: %v", name, err)
		}
	}
	// The first ten pictures are shown, in their order.
	testdb.Exec(t, address, `insert into pictures (name, product, data, place)
		select 'n' || n || '.png', 'MU-111', 'x', -n from generate_series(1, 20) n`)
	got, err := c.Lookup(t.Context(), []string{"MU-111"})
	if err != nil || len(got[0].Images) != 10 || got[0].Images[0] != "n20.png" {
		t.Error(got, err)
	}
}

// Whatever somebody searches for, the database takes it.
func TestAnyWords(t *testing.T) {
	c, _ := open(t)
	for _, text := range []string{
		"'", `\`, `\'`, "' | '", "a & b", "!", "!brush", "brush:*", ":*", "(", ")", "<->", "<2>", "''''", "\x00", "bru\x00sh", "\xff\xfe",
		"\u0301", "\u200b", "\U0001F431", "\u7334\u732b", "a'b\"c", "%", "_", "-", "--", "1-", "-1", ".5", "1.5.", "1e999", "$1", "/* */",
		strings.Repeat("a", 4000), strings.Repeat("1", 4000), strings.Repeat("\u00e9", 2000), strings.Repeat("ab ", 1300), strings.Repeat("1-", 2000), strings.Repeat("'", 4000),
	} {
		q := Query{Words: text, Categories: []string{text}, Min: -1 << 63}
		if page, err := c.Search(t.Context(), q); err != nil || page.Total != 0 {
			t.Errorf("a category %.40q finds %d products, %v", text, page.Total, err)
		}
		q.Categories = nil
		if _, err := c.Search(t.Context(), q); err != nil {
			t.Errorf("%.40q: %v", text, err)
		}
		if got, err := c.Lookup(t.Context(), []string{text}); err != nil || len(got) > 0 {
			t.Errorf("the id %.40q finds %v, %v", text, got, err)
		}
	}
}

// The shop refuses a list with a wrong product in it, so the tables have to keep
// such a product out. These are the rules of mushop-api.
func TestChecks(t *testing.T) {
	c, address := open(t)
	refused := map[string][]string{
		"id":          {"''", "null", "'a b'", "'-a'", "'a/b'", "E'a\\n'", "'\u00e9'", "repeat('a', 65)", "'MU-111'"},
		"title":       {"''", "null", "'  '", "E'\\n'", "repeat('a', 201)"},
		"brand":       {"null", "repeat('a', 101)"},
		"description": {"null", "repeat('a', 2001)"},
		"price":       {"null", "-1", "9.40", "5.00", "1000000001", "'NaN'", "'Infinity'"},
		"stock":       {"null", "-1"},
		"categories":  {"null", "'{NULL}'", "'{\"\"}'", "'{\" \"}'", "'{a,\"\"}'", "'{\"a,b\"}'", "'{{a,b},{c,d}}'", "'[2:3]={a,b}'", "array_fill('a'::text, array[11])"},
		"weight":      {"null", "repeat('a', 101)"},
		"size":        {"null", "repeat('a', 101)"},
		"colors":      {"null", "repeat('a', 101)"},
		"place":       {"null"},
	}
	accepted := map[string][]string{
		"id":         {"'a'", "'A.b_c-9'", "repeat('a', 64)"},
		"title":      {"repeat('\u00e9', 200)", "'<b>\"&'"},
		"price":      {"0", "1000000000", "round(9.4)"},
		"categories": {"'{}'", "'{a,\"Wet Food\"}'", "array_fill(repeat('a', 50), array[10])"},
	}
	add := func(column, value string) error {
		row := map[string]string{"id": "'new'", "title": "'New'", "price": "1"}
		row[column] = value
		var names, values []string
		for name, value := range row {
			names, values = append(names, name), append(values, value)
		}
		return testdb.Try(t, address, fmt.Sprintf("delete from products where id = 'new'; insert into products (%s) values (%s)",
			strings.Join(names, ", "), strings.Join(values, ", ")))
	}
	for column, values := range refused {
		for _, value := range values {
			if err := add(column, value); err == nil {
				t.Errorf("%s: %s should be refused", column, value)
			}
		}
	}
	for column, values := range accepted {
		for _, value := range values {
			if err := add(column, value); err != nil {
				t.Errorf("%s: %s should be accepted: %v", column, value, err)
			}
		}
	}
	for name, ok := range map[string]bool{
		"('a.svg', 'MU-111', 'x')": true, "('a.JPEG', 'MU-111', 'x')": true, "('b.png', 'MU-111', convert_to(repeat('a', 1048576), 'UTF8'))": true,
		"('a.gif', 'MU-111', 'x')": false, "('a', 'MU-111', 'x')": false, "('/a.svg', 'MU-111', 'x')": false, "('c.svg', 'none', 'x')": false,
		"('c.svg', 'MU-111', '')": false, "('c.svg', 'MU-111', convert_to(repeat('a', 1048577), 'UTF8'))": false,
	} {
		if err := testdb.Try(t, address, "insert into pictures (name, product, data) values "+name); ok != (err == nil) {
			t.Errorf("the picture %s: %v", name, err)
		}
	}
	// A new id takes the pictures along, and a product goes with them.
	testdb.Exec(t, address, "update products set id = 'other' where id = 'MU-111'; delete from products where id = 'MU-112'")
	if got, err := c.Lookup(t.Context(), []string{"other"}); err != nil || len(got) != 1 || !slices.Contains(got[0].Images, "MU-111.svg") {
		t.Error(got, err)
	}
	if _, err := c.Picture(t.Context(), "MU-112.svg"); !errors.Is(err, ErrNoPicture) {
		t.Error(err)
	}
}

// The shop reads at most 4 MB of an answer.
func TestLargestPage(t *testing.T) {
	c, address := open(t)
	testdb.Exec(t, address, `
		insert into products (id, title, brand, description, price, stock, categories, weight, size, colors)
		select rpad(n || '', 64, 'x'), repeat(e'\x01', 200), repeat(e'\x01', 100), repeat(e'\x01', 2000), 1000000000, 2147483647,
			array_fill(repeat(e'\x01', 50), array[10]), repeat(e'\x01', 100), repeat(e'\x01', 100), repeat(e'\x01', 100)
		from generate_series(1, 300) n;
		update products set place = 0 where length(id) = 64;
		insert into pictures (name, product, data)
		select rpad(row_number() over () || '', 60, 'x') || '.svg', id, 'x' from products, generate_series(1, 11)`)
	page, err := c.Search(t.Context(), Query{Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(page)
	if err != nil {
		t.Fatal(err)
	}
	first := page.Products[0]
	if len(page.Products) != pageSize || len(first.Title) != 200 || len(first.Images) != 10 || len(data) > 4<<20 {
		t.Errorf("%d products are %d bytes", len(page.Products), len(data))
	}
	t.Log(len(data), "bytes")
}
