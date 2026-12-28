# Changelog

## 0.1.0

The first version, for mushop-api 0.1.0.

- The products and pictures of the shop in a PostgreSQL database, from version 15 on. In an empty
  database, the program makes the tables and puts the 30 sample products of the shop in.
- A search that knows the endings of English words and shows the best match first.
- The shop goes on without the database, and finds it again by itself.
- An image for amd64 and arm64.
- Files for Docker Compose and Kubernetes: the whole shop with this catalogue and its database, or the
  catalogue alone for a database of yours.
