#!/usr/bin/env bash
# Starts the whole shop with this catalogue and a new database, changes a product
# in the database and looks for it in the shop. In the end only the image stays.
set -euo pipefail
cd "$(dirname "$0")"

export PORT=${PORT:-8089} TAG=try COMPOSE_PROJECT_NAME=mushop-catalogue-try
shop=http://127.0.0.1:$PORT
trap 'docker compose down --volumes --timeout 2' EXIT

# has asks the shop until its answer has a text in it.
has() {
  local answer=
  for _ in {1..60}; do
    answer=$(curl --silent --max-time 5 "$shop$1" || true)
    if [[ $answer == *"$2"* ]]; then
      echo "ok: $1 has $2"
      return
    fi
    sleep 1
  done
  echo "$1 has no $2, but: ${answer:0:500}" >&2
  docker compose logs --tail 30 >&2
  exit 1
}
sql() { docker compose exec -T db psql --quiet --username=mushop --command="$1"; }

docker compose up --build --detach
has /api/catalogue/MU-301 '"price":9.40'
has /api/ 'catalogue  service, answers'
sql "update products set price = 123 where id = 'MU-301'"
has /api/catalogue/MU-301 '"price":1.23'
sql "insert into products (id, title, price) values ('NEW', 'Something New', 100);
  insert into pictures (name, product, data) values ('new.svg', 'NEW', convert_to('<svg id=\"new\"/>', 'UTF8'))"
has '/api/catalogue?size=100' '"id":"NEW"'
has /api/catalogue/images/new.svg '<svg id="new"/>'

echo "The products have to stay when everything starts again."
docker compose down --timeout 5
docker compose up --detach
has /api/catalogue/MU-301 '"price":1.23'

echo "The shop goes on without the database, and finds it again."
docker compose stop db
has /api/catalogue/MU-301 'The catalog does not answer'
docker compose start db
has /api/catalogue/MU-301 '"price":1.23'
