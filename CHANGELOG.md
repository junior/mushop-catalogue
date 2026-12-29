# Changelog

## 0.1.1

The shop starts with mushop-api 0.1.1 and its storefront 3.2.2: products without a brand no longer make an empty
line in the filter. The program of the catalogue is the same as in 0.1.0. So if you run it beside a shop that you
had already, update that shop instead.

Your products stay. Carts, new customers and orders are in the memory of mushop-api. They are gone after the
update, and everybody is signed out.

## 0.1.0

The first version, for mushop-api 0.1.0.

- The products and pictures of the shop in a PostgreSQL database, from version 15 on. In an empty
  database, the program makes the tables and puts the 30 sample products of the shop in.
- A search that knows the endings of English words and shows the best match first.
- The shop goes on without the database, and finds it again by itself.
- An image for amd64 and arm64.
- Files for Docker Compose and Kubernetes: the whole shop with this catalogue and its database, or the
  catalogue alone for a database of yours.
