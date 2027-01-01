#!/usr/bin/env bash
# 호출 경보의 리허설. 장애를 만들어 경보가 울리는지, 런북의 명령이 도는지, 고친 뒤 경보가 꺼지는지 봄. 13분쯤 걸림
# 필요한 것: docker, psql, openssl, go. 만든 컨테이너는 끝날 때 지움
set -euo pipefail
cd "$(dirname "$0")/../.."
tls=$(mktemp -d)
db=$(docker run -d --rm -e POSTGRES_PASSWORD=ci -p 127.0.0.1::5432 postgres:18.7)
trap 'docker rm -f "$db" >/dev/null; rm -r "${tls:?}"' EXIT
tools/postgres-tls.sh "$db" "$tls"
export PGHOST=127.0.0.1 PGUSER=postgres PGPASSWORD=ci PGSSLMODE=verify-full PGSSLROOTCERT="$tls/server.crt"
PGPORT=$(docker port "$db" 5432 | head -1 | sed 's/.*://')
export PGPORT
go test -tags integration,rehearse -count=1 -timeout 30m -v ./tools/rehearse
