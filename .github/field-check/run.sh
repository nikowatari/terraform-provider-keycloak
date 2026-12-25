#!/usr/bin/env bash
# run.sh keycloak   start Keycloak with everything that the acceptance tests need (PERMISSIONS=v1 or v2)
# run.sh record     run the tests of a shard, and write the configurations of all objects to work/corpus
# run.sh reproduce  make an example for each finding of a shard, and run it with real Terraform: work/reproductions-<shard>.json
# run.sh check      check the fields of a shard with the configurations from corpus/corpus-*, and write work/steps.jsonl
#
# The tests are expected in provider-source, as the build job of field-check.yml makes them.
set -euo pipefail
cd "$(dirname "$0")/../.."
here=$PWD check=$PWD/.github/field-check source=$PWD/provider-source work=$PWD/work
mkdir -p "$work"
chmod +x "$source/provider.test" "$source"/scripts/*.sh

export KEYCLOAK_CLIENT_ID=terraform KEYCLOAK_CLIENT_SECRET=884e0f95-0f42-4a63-9b1f-94274655669e KEYCLOAK_CLIENT_TIMEOUT=120
export KEYCLOAK_REALM=master KEYCLOAK_URL=http://localhost:8080 KEYCLOAK_TEST_PASSWORD_GRANT=true
export TF_ACC=1 CHECKPOINT_DISABLE=1

# select_tests <arguments of shards.py>: sets TESTS, ONLY and PLAN
select_tests() {
  ONLY='' TESTS='' PLAN=''
  eval "$(python3 "$check/shards.py" "$@")"
}

run_tests() {
  local skip='' log crashed
  for i in 1 2 3 4 5 6; do
    log=$work/$1-$i.log
    export FIELD_CHECK_MINUTES=$((55 - SECONDS / 60)) # the job has a limit of 75 minutes
    # tests can fail here, because the check changes their objects: only the written files count
    (cd "$source/provider" && "$source/provider.test" -test.v -test.timeout 60m -test.parallel 4 -test.run "$TESTS" ${skip:+-test.skip "^($skip)$"}) > "$log" 2>&1 || true
    echo "$(grep -cE '^--- (PASS|FAIL|SKIP)' "$log") tests"
    # a test can also crash when its object isn't as expected, and that stops all others: continue without it
    grep -qE '^panic:|^FAIL.*panic' "$log" || break
    crashed=$(sed -n '/^panic:/,$p' "$log" | grep -oE 'provider\.TestAcc\w+' | head -1 | cut -d. -f2)
    [ -n "$crashed" ] || break
    echo "$crashed crashed"
    skip=${skip:+$skip|}$crashed
    delete_realms
  done
}

# delete_realms removes what a crashed run left behind
delete_realms() {
  local token realm
  token=$(curl -s -d username=keycloak -d password=password -d client_id=admin-cli -d grant_type=password \
    http://localhost:8080/realms/master/protocol/openid-connect/token | jq -r .access_token)
  for realm in $(curl -s -H "Authorization: Bearer $token" 'http://localhost:8080/admin/realms?briefRepresentation=true' | jq -r '.[].realm | select(startswith("tf-acc"))'); do
    curl -s -o /dev/null -X DELETE -H "Authorization: Bearer $token" "http://localhost:8080/admin/realms/$realm"
  done
}

case $1 in
keycloak)
  # like upstream's test workflow: with the built-in database, parallel changes fail at random with error 500
  docker network create keycloak
  docker run -d --name postgres --network keycloak -e POSTGRES_DB=keycloak -e POSTGRES_USER=keycloak -e POSTGRES_PASSWORD=password \
    postgres:16 -c fsync=off -c max_connections=200
  timeout 60 bash -c 'until docker exec postgres pg_isready -h localhost -U keycloak -d keycloak; do sleep 1; done'
  docker run -d --name keycloak --network keycloak -p 8080:8080 \
    -e KC_DB=postgres -e KC_DB_URL=jdbc:postgresql://postgres/keycloak -e KC_DB_USERNAME=keycloak -e KC_DB_PASSWORD=password \
    -e KC_BOOTSTRAP_ADMIN_USERNAME=keycloak -e KC_BOOTSTRAP_ADMIN_PASSWORD=password \
    -e KC_FEATURES="preview,admin-fine-grained-authz:$PERMISSIONS" \
    -v "$source/provider/testdata:/opt/keycloak/testdata" \
    -v "$source/custom-user-federation-example/build/libs/custom-user-federation-example-all.jar:/opt/keycloak/providers/custom-user-federation-example-all.jar" \
    -v "$source/custom-authz-policy-example/build/keycloak-authz-policy-example.jar:/opt/keycloak/providers/keycloak-authz-policy-example.jar" \
    "quay.io/keycloak/keycloak:$KEYCLOAK_VERSION" start-dev
  docker exec keycloak cp -a /opt/keycloak/testdata/tf-acc-keystore /opt/keycloak/data/
  # the first requests can fail, because the admin user is created last
  timeout 240 bash -c 'until curl -sf -o /dev/null -d username=keycloak -d password=password -d client_id=admin-cli -d grant_type=password \
    http://localhost:8080/realms/master/protocol/openid-connect/token; do sleep 2; done' || { docker logs keycloak | tail -50; exit 1; }
  "$source/scripts/create-terraform-client.sh"
  ;;
record)
  mkdir -p "$work/corpus"
  (cd "$source/provider" && "$source/provider.test" -test.list .) > "$work/names"
  select_tests record "$work/names" "$SHARD" "$SHARDS" "${TEST_NAMES:-.}"
  FIELD_CHECK=record FIELD_CHECK_CORPUS="$work/corpus" run_tests record
  ls "$work/corpus" | wc -l | sed 's/$/ resources/'
  ;;
check)
  for v in v1 v2; do
    mkdir -p "$work/$v"
    for f in "$here"/corpus/corpus-$v-*/*.jsonl; do cat "$f" >> "$work/$v/$(basename "$f")"; done
  done
  (cd "$source/provider" && FIELD_CHECK_FIELDS="$work/fields.jsonl" "$source/provider.test" -test.run '^TestFieldCheckList$' > /dev/null)
  other=''
  [ "$PERMISSIONS" = v2 ] || other=$work/v2
  select_tests check "$work/$PERMISSIONS" "$work/fields.jsonl" "$SHARD" "$SHARDS" $other
  echo "$ONLY"
  touch "$work/steps.jsonl"
  echo "$PLAN" > "$work/plan.json"
  export FIELD_CHECK=check FIELD_CHECK_CORPUS="$work/$PERMISSIONS" FIELD_CHECK_ONLY="$ONLY" FIELD_CHECK_OUT="$work/steps.jsonl"
  FIELD_CHECK_PLAN="$work/plan.json" run_tests check
  # fields that are left, because their test failed, can be checked with the objects of any other test
  run_tests check-rest
  wc -l < "$work/steps.jsonl" | sed 's/$/ changes/'
  ;;
reproduce)
  # a normal Keycloak, one with all preview features, and one with the old permissions
  docker network create keycloak
  docker run -d --name postgres --network keycloak -e POSTGRES_USER=keycloak -e POSTGRES_PASSWORD=password postgres:16 -c fsync=off -c max_connections=400
  timeout 60 bash -c 'until docker exec postgres pg_isready -h localhost -U keycloak; do sleep 1; done'
  start() { # name, port, features
    docker exec postgres createdb -h localhost -U keycloak "$1"
    docker run -d --name "$1" --network keycloak -p "$2:8080" -e KC_DB=postgres -e "KC_DB_URL=jdbc:postgresql://postgres/$1" \
      -e KC_DB_USERNAME=keycloak -e KC_DB_PASSWORD=password -e KC_BOOTSTRAP_ADMIN_USERNAME=admin -e KC_BOOTSTRAP_ADMIN_PASSWORD=admin \
      -e JAVA_OPTS_KC_HEAP="-Xms64m -Xmx1200m" "quay.io/keycloak/keycloak:$KEYCLOAK_VERSION" start-dev ${3:+"--features=$3"}
  }
  start plain 8081 ''
  start preview 8082 preview
  start v1 8083 preview,admin-fine-grained-authz:v1
  for port in 8081 8082 8083; do
    timeout 300 bash -c "until curl -sf -o /dev/null -d username=admin -d password=admin -d client_id=admin-cli -d grant_type=password \
      http://localhost:$port/realms/master/protocol/openid-connect/token; do sleep 2; done"
  done
  chmod +x "$source/bin/terraform-provider-keycloak"
  cat steps/*/fields.jsonl | sort -u > "$work/fields.jsonl"
  python3 "$check/report.py" --fields "$work/fields.jsonl" --accepted "$check/accepted.json" --findings "$work/findings.json" steps/*/steps.jsonl
  python3 "$check/reproduce.py" --findings "$work/findings.json" --out "$work/reproductions-$SHARD.json" --provider "$source/bin" --shard "$SHARD/$SHARDS" \
    --servers plain=http://localhost:8081,preview=http://localhost:8082,v1=http://localhost:8083
  ;;
esac
