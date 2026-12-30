# MuShop Catalogue

The products of the [MuShop](https://github.com/junior/mushop-api) demo shop in a PostgreSQL database.
The shop comes with a sample catalogue, which nobody can change while it runs. This service takes its
place: put a product into the database, and it is in the shop.

```mermaid
flowchart LR
  people([People]) --> shop
  assistants([AI assistants]) --> shop
  shop[mushop-api<br>the rules of the shop]
  shop --> pages[storefront<br>the pages]
  shop -->|products, pictures, search| catalogue[mushop-catalogue<br>this program]
  catalogue --> database[(PostgreSQL)]
```

Once its tables are there, it only reads, so nobody can change your products through the shop.

## Start it

You need Docker and a checkout of this repository:

```sh
docker compose up
```

This starts the whole shop: its pages, its rules, this catalogue and a database with 30 sample products.
Then open http://localhost:8080. If that port is taken: `PORT=9000 docker compose up`.
http://localhost:8080/api/ says "service, answers" beside the catalogue.

`docker compose down` stops everything and keeps the products. With `--volumes` it deletes them, too.

## Change the products

Everything is in two tables, `products` and `pictures`. While the shop runs, this makes a brush cheaper, from a
second terminal in the same folder:

```sh
docker compose exec db psql -U mushop -c "update products set price = 500 where id = 'MU-301'"
```

Look at http://localhost:8080/product.html?id=MU-301: it costs $5.00 now. Prices are in cents.

A new product needs an id, a title and a price. Without `stock` it is sold out:

```sh
docker compose exec db psql -U mushop -c "insert into products (id, title, brand, description, price, stock, categories)
  values ('BOX-1', 'Cardboard Castle', 'Moving Day', 'Came with something else in it.', 1999, 5, '{Storage}')"
```

The storefront knows [the categories of the sample](internal/catalogue/sample/products.json) and shows them
in four departments. All others are under "More".

This adds a picture to it, from a file `castle.jpg` of yours. SVG, PNG, JPEG, WebP and AVIF work, up to 1 MB
each. The first one is the main picture:

```sh
echo "insert into pictures (product, name, data)
  values ('BOX-1', 'castle.jpg', decode('$(base64 < castle.jpg)', 'base64'))" |
  docker compose exec -T db psql -U mushop
```

A picture stays in the browser of a visitor for five minutes, so give a new one a new name. The database
refuses what the shop does not take, but it does not look into a picture.
[tables.sql](internal/catalogue/tables.sql) has all columns and their rules.

## Your own database

Any PostgreSQL from version 15 on will do. It has to be near, because every answer has to come within 0.8 seconds,
also over a new connection. Its administrator makes a user, and an empty database that belongs to this user:

```sql
create user mushop password 'a password of yours';
grant mushop to current_user; -- for an administrator who is not a superuser, as in most clouds
create database mushop owner mushop;
```

The program needs Go 1.27. The shop from above has port 8080, so the program gets another one:

```sh
export MUSHOP_LISTEN=localhost:9000 MUSHOP_OPS_LISTEN=localhost:9001 PGPASSWORD='a password of yours'
MUSHOP_DATABASE='postgres://mushop@db.example.com/mushop?sslmode=verify-full' go run .
```

`curl 'http://localhost:9000/lookup?id=MU-301'` shows what it tells the shop about a brush.

In an empty database, the program makes the tables and puts the sample products in. It never does that again, so
you can delete them all. After that, a user who can only read is enough. Connected to the database `mushop`, the
administrator makes one:

```sql
create user mushop_reader password 'another one';
grant select on all tables in schema public to mushop_reader;
```

Give the program this second user, and keep the first one for your changes. Stop the program before you put a backup
into an empty database, or the sample products may be there first.

If the database is away, the shop says so and goes on without products. They come back with it.

## Use it with a shop that you have

The shop has one setting for it. While the catalogue from the last section runs, this starts a shop in a second
terminal, from a checkout of mushop-api. Stop the one from above first, because it has the same port:

```sh
MUSHOP_CATALOGUE=http://localhost:9000 go run .
```

## Run it in a cluster

This starts the whole shop with a small PostgreSQL. It needs `git` on your machine, and a default StorageClass in
the cluster for the products:

```sh
kubectl apply -k "https://github.com/junior/mushop-catalogue/deploy/kubernetes/shop?ref=v0.1.1"
kubectl -n mushop create secret generic catalogue --from-literal=password="$(openssl rand -hex 24)"
kubectl -n mushop wait --for=condition=Available deployment --all --timeout=5m
kubectl -n mushop port-forward service/mushop-api 8080:80
```

The catalogue and its database wait until the secret is there. The last command stays, and the shop is at
http://localhost:8080. To change a price:

```sh
kubectl -n mushop exec catalogue-db-0 -- psql -U mushop -c "update products set price = 500 where id = 'MU-301'"
```

To update the shop, use the first command again, with the newer version behind `ref=`. Your products stay. Carts, new
customers and orders are in the memory of mushop-api, and gone afterwards.

`kubectl delete namespace mushop` removes everything, also the products.

That PostgreSQL is only for a try: it has one copy and no backups. To use a database of yours, begin with a checkout
and [the first lines of this file](deploy/kubernetes/shop/kustomization.yaml). If the shop runs in the cluster
already, [this folder](deploy/kubernetes/base/kustomization.yaml) has the catalogue alone. Then tell the shop where
it is:

```sh
kubectl -n mushop set env deployment/mushop-api MUSHOP_CATALOGUE=http://catalogue
```

In [the Helm chart](https://github.com/junior/mushop-helm), the value `catalogue` takes the same address.

## Settings

All are environment variables.

| Name | Default | |
|---|---|---|
| `MUSHOP_DATABASE` | | the address of the database, like `postgres://user@host:5432/name`. The program needs it |
| `PGPASSWORD` | | the password for it |
| `MUSHOP_LISTEN` | `localhost:8080`, in the image `:8080` | where the shop finds the catalogue |
| `MUSHOP_OPS_LISTEN` | `localhost:8081`, in the image `:8081` | where `/healthz`, `/readyz` and `/metrics` are |

User, host and name have to be in the address. For the rest, most of [the other variables of
PostgreSQL](https://www.postgresql.org/docs/current/libpq-envars.html) work as well, like `PGSSLROOTCERT`. If nothing
says `sslmode`, the connection is encrypted when the database offers it, but nobody checks its certificate.

## How it searches

PostgreSQL does it, with its rules for English: "brushes" finds a brush. A product needs only one of the words. More
of them put it higher, and a word in the title counts more than one in the description. The beginning of a word is
mostly enough, if it has at least four letters.

The helper in the chat and AI assistants search this way. The search field of the pages does not ask the database:
it finds the products that have every word just as it was typed.

## Make your own image

After a change to the program, this builds it and starts the shop with it:

```sh
docker compose up --build
```

`docker compose pull` brings the published image back. On Docker Hub, the same image is `mushop/mushop-catalogue`.

To push the image to a registry of yours, give it a name of yours:

```sh
REGISTRY=docker.io/you TAG=1.0 docker compose build --push catalogue
```

It fits the processor of your machine. `DOCKER_DEFAULT_PLATFORM=linux/amd64` in front of the command makes one for
most clusters, also on a Mac with Apple silicon. In a cluster, this takes it:
`kubectl -n mushop set image deployment/catalogue catalogue=docker.io/you/mushop-catalogue:1.0`

GitHub can do it for you, for both processors. Fork this repository and switch on its workflows under
"Actions". Then push a tag with the newest version in [CHANGELOG.md](CHANGELOG.md) and a word of yours, like
`v0.1.1-mine.1`, and the image is `ghcr.io/your-name/mushop-catalogue:0.1.1-mine.1`. It comes only if all
tests pass. If others cannot get it, make it public in its settings on GitHub.

For Docker Hub as well, make a public repository `mushop-catalogue` there, and a token that may read and write.
Then open "Secrets and variables" and "Actions" in the settings of your fork. Add the token as the secret
`DOCKERHUB_TOKEN`, and your name on Docker Hub as the variable `DOCKERHUB_USERNAME`. For a version that is out
already, run the workflow "Docker Hub" under "Actions".

GitHub signs where our image comes from. This checks it:
`gh attestation verify oci://ghcr.io/junior/mushop-catalogue:latest --repo junior/mushop-catalogue`

## What it does not do

- It has no pages and no calls to change a product. Any tool for PostgreSQL can do that.
- The number in stock stays the same, whatever people order, as in the rest of the demo.
- The search knows only English and forgives no typos.
- The pages of the shop show the first 1,000 products only.

## Work on it

```sh
docker run --rm -d --name mushop-test -e POSTGRES_PASSWORD=test -p 127.0.0.1:5433:5432 postgres:19-alpine
until docker exec mushop-test pg_isready --host=127.0.0.1; do sleep 1; done
MUSHOP_TEST_DATABASE=postgres://postgres:test@localhost:5433/postgres go test ./...
docker stop mushop-test
```

Every test makes a database of its own there. Without `MUSHOP_TEST_DATABASE`, those that need one are left out.
[try.sh](try.sh) builds the image, starts the whole shop and changes products in it.

| Folder | |
|---|---|
| [internal/catalogue](internal/catalogue) | the products in the database: tables, search, connection |
| [internal/web](internal/web) | the calls of the shop, the log and the numbers |
| [internal/testdb](internal/testdb) | databases for the tests |
| [deploy/kubernetes](deploy/kubernetes) | files for a cluster |

What the shop asks a catalogue, and what it wants to hear, is written down in
[docs/services.md](https://github.com/junior/mushop-api/blob/main/docs/services.md) of mushop-api.

## License

Apache License 2.0, see [LICENSE](LICENSE).
