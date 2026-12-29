#!/usr/bin/env bash
# 시험용 Postgres 컨테이너에 TLS를 켬. 배포의 bot-migrate가 PGSSLMODE=verify-full만 받음
# 사용법: tools/postgres-tls.sh <컨테이너> <인증서를 둘 폴더>. 접속하는 쪽은 PGSSLROOTCERT=<폴더>/server.crt를 줌
# 필요한 것: docker, openssl
set -euo pipefail
db=$1 dir=$2
mkdir -p "$dir"

# CN도 주소로 둠. 15보다 낮은 libpq는 IP SAN을 보지 않고 CN을 대조함
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=127.0.0.1 \
  -addext subjectAltName=IP:127.0.0.1 -keyout "$dir/server.key" -out "$dir/server.crt" 2>"$dir/openssl.log" ||
  { cat "$dir/openssl.log" >&2; exit 1; }

sql() { docker exec "$db" psql -qXAt -v ON_ERROR_STOP=1 -U postgres "$@"; }
# wait_for <설명> <명령>
wait_for() {
  for _ in $(seq 60); do
    ! "${@:2}" || return 0
    sleep 1
  done
  echo "60초 안에 끝나지 않음: $1" >&2
  return 1
}
# 이미지는 초기화를 마치기 전에 TCP를 열지 않음
wait_for "Postgres 시작" docker exec "$db" pg_isready -q -h 127.0.0.1
for file in server.key server.crt; do
  # shellcheck disable=SC2016 # PGDATA는 컨테이너의 값
  docker exec -i -u postgres "$db" sh -c 'umask 077; cat >"$PGDATA/$1"' sh "$file" <"$dir/$file"
done
sql -c "ALTER SYSTEM SET ssl = on" -c "SELECT pg_reload_conf()" >/dev/null
uses_tls() { [ "$(sql -c 'SHOW ssl')" = on ]; }
wait_for "TLS 켜기" uses_tls
