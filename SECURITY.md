# Security

## Report a problem

Use "Report a vulnerability" on the Security page of this repository. Only the maintainers can read
such a report. Please do not open a public issue for it.

The newest version gets the fixes.

## What it is made for

This is a part of a demo shop. It holds products and pictures, and nothing about people.

- Port 8080 is for the shop only. The program answers whoever calls it, but nobody can change anything
  through it.
- Port 8081 is for you only. It has the health and the numbers of the program.
- Whoever can write into the database decides what the shop shows. The program itself needs that right only
  to make the tables. [The README](README.md#your-own-database) shows how to take it away. In the small
  databases of this repository it even is a superuser, so they are only for a try.
- Keep the password out of the address of the database, and out of your repository. `PGPASSWORD` is for it.
- If the way to the database leaves your machine or your cluster, end its address with
  `?sslmode=verify-full`. Without that, nobody checks whether it is the right server.

The log has no password, and nothing that somebody has searched for.
