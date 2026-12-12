#!/usr/bin/env bash
# GitLab, Gitea and Forgejo connections (ADR 0044) end to end against the local dev stack, with a
# real Gitea and a real Forgejo in containers on the stack's network. For each:
#
#   1. a connection is added with an access token; Forgejo is told apart from Gitea
#   2. the workspace's pickers list the private repository and its branches; another workspace's
#      list nothing of it
#   3. a service builds the private repository (the token goes to the build) and answers
#   4. Servera made a webhook on the repository; a push deploys through it within seconds, and the
#      commit gets Servera's status
#   5. a push that is not signed with the hook's secret is refused
#   6. a workspace not given the connection cannot build the private repository
#   7. a pull request gets a preview environment running its branch, with Servera's comment on it,
#      and closing it deletes the preview (ADR 0045)
#   8. Wait for CI: a push waits for the commit's CI status, deploys when it passes and is skipped
#      when it fails. Deleting the service removes a deployment that's still waiting.
#   9. removing the connection removes the webhook and the workspace's grant
#
# GitLab's API is covered by internal/server/gitconn_test.go; a real GitLab is too heavy here.
# The servers answer over plain HTTP on the stack's network (private, ADR 0044); the services run
# on node 1, whose agent can resolve the servers' names.
#
# Usage: scripts/git-providers-test.sh [gitea|forgejo ...]     (default: both)
#        KEEP=1 scripts/git-providers-test.sh                  (leave the Git servers running)
set -euo pipefail

URL=${SERVERA_URL:-http://servera.localhost}
EMAIL=${SERVERA_EMAIL:-admin@example.com}
PASSWORD=${SERVERA_PASSWORD:-correct-horse-battery}
WORK=$(mktemp -d)
JAR=$WORK/jar
STAMP=$(date +%H%M%S)
FAILED=0
KINDS=("$@")
[ ${#KINDS[@]} -eq 0 ] && KINDS=(gitea forgejo)
PROJECTS=()
CONNS=()

ok() { printf '\033[32m✔ %s\033[0m\n' "$*"; }
fail() { printf '\033[31m✖ %s\033[0m\n' "$*"; FAILED=1; }
step() { printf '\n\033[1;36m▸ %s\033[0m\n' "$*"; }
req() { curl -sS -b "$JAR" -c "$JAR" -X "$1" "$URL/api/v1$2" -H "Content-Type: application/json" -H "Origin: $URL" ${3:+-d "$3"} -w '\n%{http_code}'; }
api() { local out; out=$(req "$@"); [[ $(tail -n1 <<<"$out") == 2* ]] || { echo "$1 $2: $out" >&2; return 1; }; sed '$d' <<<"$out"; }
code() { req "$@" | tail -n1; }
json() { python3 -c "import sys,json; d=json.load(sys.stdin); print($1)"; }
psql() { docker exec -i servera-db psql -U servera -d servera -tAq "$@"; }

cleanup() {
  for c in ${CONNS[@]+"${CONNS[@]}"}; do code DELETE "/git/connections/$c" >/dev/null 2>&1 || true; done
  for p in ${PROJECTS[@]+"${PROJECTS[@]}"}; do
    name=$(api GET "/projects/$p" 2>/dev/null | json 'd["project"]["name"]' 2>/dev/null || true)
    [ -n "$name" ] && code DELETE "/projects/$p" "{\"confirmName\":\"$name\",\"skipFinalBackup\":true}" >/dev/null 2>&1 || true
  done
  psql -c "UPDATE workspaces SET deleted_at=now() WHERE name LIKE 'Git $STAMP%' AND deleted_at IS NULL;
           UPDATE nodes SET schedulable=true WHERE name IN ('node2','node3');" >/dev/null 2>&1 || true
  # KEEP=1 leaves the Git servers running for the next run.
  [ "${KEEP:-}" = 1 ] || docker rm -f servera-gitea servera-forgejo >/dev/null 2>&1 || true
  rm -rf "$WORK"
}
trap cleanup EXIT INT TERM

code POST /auth/login "$(printf '{"email":"%s","password":"%s"}' "$EMAIL" "$PASSWORD")" >/dev/null
W=$(api GET /me | json 'd["workspaces"][0]["id"]')
W2=$(api POST /workspaces "{\"name\":\"Git $STAMP other\",\"github\":[]}" | json 'd["id"]')
# The services run on node 1: its agent resolves the Git servers' names on the stack's network.
psql -c "UPDATE nodes SET schedulable=false WHERE name IN ('node2','node3');" >/dev/null
EDGE_IP=$(docker inspect servera-edge -f '{{(index .NetworkSettings.Networks "servera-system").IPAddress}}')

# start_server KIND: a Gitea or Forgejo named servera-KIND on the stack's network, its admin and a
# token. Prints the token.
start_server() {
  local kind=$1 name=servera-$1 image cli port
  case $kind in
    gitea) image=gitea/gitea:1; cli=gitea; port=3300 ;;
    forgejo) image=codeberg.org/forgejo/forgejo:11; cli=forgejo; port=3301 ;;
  esac
  local prefix=GITEA
  if [ -z "$(docker ps -q -f name="^$name$")" ]; then
    docker rm -f "$name" >/dev/null 2>&1 || true
    docker run -d --name "$name" --network servera-system -p "127.0.0.1:$port:3000" \
      --add-host "servera.localhost:$EDGE_IP" \
      -e USER_UID=1000 -e USER_GID=1000 \
      -e "${prefix}__security__INSTALL_LOCK=true" \
      -e "${prefix}__server__ROOT_URL=http://$name:3000/" \
      -e "${prefix}__server__DOMAIN=$name" \
      -e "${prefix}__webhook__ALLOWED_HOST_LIST=*" \
      -e "${prefix}__webhook__DELIVER_TIMEOUT=10" \
      -e "${prefix}__database__DB_TYPE=sqlite3" \
      "$image" >/dev/null
  fi
  for _ in $(seq 1 90); do curl -sf "http://127.0.0.1:$port/api/v1/version" >/dev/null && break; sleep 1; done
  docker exec -u 1000 "$name" $cli admin user create --admin --username servera --password "servera-test-pw-123" \
    --email "servera@$kind.lan" --must-change-password=false >/dev/null 2>&1 || true
  docker exec -u 1000 "$name" $cli admin user generate-access-token --username servera --token-name "t$STAMP" \
    --scopes all --raw 2>/dev/null | tail -n1
}

for kind in "${KINDS[@]}"; do
  step "$kind: the server and a private repository"
  TOKEN=$(start_server "$kind")
  case $kind in gitea) PORT=3300 ;; forgejo) PORT=3301 ;; esac
  [ -n "$TOKEN" ] && ok "$kind runs, with an admin and an access token" || { fail "$kind: no token"; continue; }
  H=(-H "Authorization: token $TOKEN" -H "Content-Type: application/json")
  GAPI="http://127.0.0.1:$PORT/api/v1"
  REPO=app-$STAMP
  curl -sf "${H[@]}" -X POST "$GAPI/user/repos" -d "{\"name\":\"$REPO\",\"private\":true,\"default_branch\":\"main\"}" >/dev/null
  SRC=$WORK/$kind-src
  mkdir -p "$SRC"
  (
    cd "$SRC"
    git init -q -b main
    git config user.email t@e.st && git config user.name test
    printf 'FROM busybox:1.37\nCOPY index.html /www/index.html\nCMD ["httpd", "-f", "-p", "8080", "-h", "/www"]\n' >Dockerfile
    echo "v1 $STAMP" >index.html
    git add . && git commit -qm v1
    git push -q "http://servera:$TOKEN@127.0.0.1:$PORT/servera/$REPO.git" main
  )
  ok "a private repository with a Dockerfile, pushed"
  CLONE="http://servera-$kind:3000/servera/$REPO.git"

  step "$kind: the connection"
  BODY=$(printf '{"kind":"gitea","baseUrl":"http://servera-%s:3000","token":"%s","workspaces":["%s"]}' "$kind" "$TOKEN" "$W")
  [ "$(code POST /git/connections '{"kind":"gitea","baseUrl":"http://git.example.com","token":"x","workspaces":[]}')" = 422 ] && ok "plain http:// to a public address is refused" || fail "a public http:// address was taken"
  [ "$(code POST /git/connections "$(printf '{"kind":"gitea","baseUrl":"http://servera-%s:3000","token":"wrong","workspaces":[]}' "$kind")")" = 422 ] && ok "a wrong token is refused" || fail "a wrong token was taken"
  C=$(api POST /git/connections "$BODY")
  CID=$(echo "$C" | json 'd["id"]'); CONNS+=("$CID")
  [ "$(echo "$C" | json '(d["account"], d.get("flavor",""), d["insecure"])')" = "('servera', '$([ "$kind" = forgejo ] && echo forgejo)', True)" ] && ok "connected as servera; $kind recognised; marked plain HTTP" || fail "connection: $C"

  step "$kind: pickers"
  REPOS=$(api GET "/git/repos?workspace=$W")
  [ "$(echo "$REPOS" | json "[(r['private'], r['provider'], r['cloneUrl']) for r in d if r['fullName']=='servera/$REPO']")" = "[(True, '$kind', '$CLONE')]" ] && ok "the workspace lists the private repository" || fail "repos: $REPOS"
  [ "$(api GET "/git/repos?workspace=$W2" | json "sum(1 for r in d if r['fullName']=='servera/$REPO')")" = 0 ] && ok "a workspace not given the connection does not" || fail "another workspace lists it"
  # Gitea and Forgejo list a new repository's branches a moment after its first push.
  for _ in $(seq 1 20); do
    BR=$(api GET "/git/branches?repo=$CLONE&workspace=$W" | json '(d["defaultBranch"], d["private"], d["branches"])')
    [ "$BR" = "('main', True, ['main'])" ] && break
    sleep 0.5
  done
  [ "$BR" = "('main', True, ['main'])" ] && ok "its branches are read" || fail "branches: $BR"
  [ "$(code GET "/git/branches?repo=$CLONE&workspace=$W2")" = 404 ] && ok "not from the other workspace" || fail "the other workspace read the branches"

  step "$kind: a build of the private repository"
  RES=$(api POST /projects "{\"name\":\"git $kind $STAMP\",\"workspaceId\":\"$W\"}")
  P=$(echo "$RES" | json 'd["project"]["id"]'); E=$(echo "$RES" | json 'd["environment"]["id"]'); PROJECTS+=("$P")
  S=$(api POST "/projects/$P/services?environment=$E" "{\"name\":\"web\",\"source\":{\"type\":\"repo\",\"repo\":\"$CLONE\",\"branch\":\"main\"},\"deploy\":true}" | json 'd["id"]')
  api POST "/services/$S/domains?environment=$E" '{}' >/dev/null
  status=""
  for _ in $(seq 1 120); do
    status=$(api GET "/services/$S/deployments?environment=$E" | json 'd[0]["status"] if d else ""')
    case $status in active | failed | crashed) break ;; esac
    sleep 3
  done
  [ "$status" = active ] && ok "built with the connection's token and running" || fail "first deployment: $status"
  HOST=$(api GET "/services/$S/domains?environment=$E" | json 'd[0]["hostname"]')
  [ "$(curl -s --resolve "$HOST:80:127.0.0.1" "http://$HOST/")" = "v1 $STAMP" ] && ok "it answers v1" || fail "the app does not answer v1"

  step "$kind: a webhook, and a push deploys through it"
  hook=""
  for _ in $(seq 1 30); do
    hook=$(curl -sf "${H[@]}" "$GAPI/repos/servera/$REPO/hooks" | json "[h['config']['url'] for h in d]")
    [[ $hook == *"/api/v1/git/$CID/push"* ]] && break
    sleep 2
  done
  [[ $hook == *"/api/v1/git/$CID/push"* ]] && ok "Servera made the repository's webhook" || fail "no webhook: $hook"
  # Polling (every 30 s) may see a push a moment before its webhook arrives; the deploy happens
  # either way, so a push polling caught is tried once more to show the webhook's.
  via="" dep="" took=0
  for attempt in 1 2 3; do
    (cd "$SRC" && echo "v2 $STAMP" >index.html && echo "$attempt" >attempt && git add -A && git commit -qm "v2 ($attempt)" &&
      git push -q "http://servera:$TOKEN@127.0.0.1:$PORT/servera/$REPO.git" main)
    SHA=$(cd "$SRC" && git rev-parse HEAD)
    pushed=$(date +%s)
    dep=""
    for _ in $(seq 1 20); do
      dep=$(api GET "/services/$S/deployments?environment=$E" | json "next((x['id'] for x in d if x['source'].get('commit')=='$SHA'), '')")
      [ -n "$dep" ] && break
      sleep 1
    done
    took=$(($(date +%s) - pushed))
    via=$(psql -c "SELECT data->>'via' FROM audit_log WHERE action='deployment.push' AND target_id='${dep:-00000000-0000-0000-0000-000000000000}' LIMIT 1")
    [ "$via" = webhook ] && break
    sleep 5
  done
  [ -n "$dep" ] && [ "$via" = webhook ] && ok "the push made a deployment through the webhook in ${took}s" || fail "no webhook deployment of the push (via=$via, ${took}s)"
  for _ in $(seq 1 120); do
    st=$(api GET "/services/$S/deployments?environment=$E" | json "next((x['status'] for x in d if x['id']=='$dep'), '')")
    case $st in active | failed | crashed) break ;; esac
    sleep 3
  done
  # The edge moves traffic to the new replica as the deployment turns active; allow it a moment.
  body=""
  for i in $(seq 0 20); do
    body=$(curl -s --resolve "$HOST:80:127.0.0.1" "http://$HOST/")
    [ "$body" = "v2 $STAMP" ] && break
    sleep 0.5
  done
  [ "$body" = "v2 $STAMP" ] && ok "it answers v2 ($((i * 500)) ms after active)" || fail "the app does not answer v2 ($st): $body"
  statuses=""
  for _ in $(seq 1 15); do
    statuses=$(curl -sf "${H[@]}" "$GAPI/repos/servera/$REPO/statuses/$SHA" | json "sorted(set((s['context'].split(' ')[0], s['status']) for s in d))" 2>/dev/null || true)
    [[ $statuses == *success* ]] && break
    sleep 2
  done
  [[ $statuses == *"servera/web"*success* ]] && ok "the commit shows Servera's status: $statuses" || fail "commit statuses: $statuses"

  step "$kind: a pull request preview"
  api PUT "/projects/$P/previews" '{"enabled":true}' >/dev/null
  (cd "$SRC" && git checkout -q -b feature && echo "pr $STAMP" >index.html && git commit -qam "pr" &&
    git push -q "http://servera:$TOKEN@127.0.0.1:$PORT/servera/$REPO.git" feature && git checkout -q main)
  PR=$(curl -sf "${H[@]}" -X POST "$GAPI/repos/servera/$REPO/pulls" -d '{"head":"feature","base":"main","title":"Try it"}' | json 'd["number"]')
  opened=$(date +%s)
  PENV=""
  for _ in $(seq 1 40); do
    PENV=$(api GET "/projects/$P/previews" | json "next((p['environmentId'] for p in d['previews'] if p['number']==$PR and p['state']=='active'), '')")
    [ -n "$PENV" ] && break
    sleep 2
  done
  [ -n "$PENV" ] && ok "pull request #$PR got a preview environment in $(($(date +%s) - opened))s" || fail "no preview for #$PR"
  if [ -n "$PENV" ]; then
    pst=""
    for _ in $(seq 1 100); do
      pst=$(api GET "/services/$S/deployments?environment=$PENV" | json 'd[0]["status"] if d else ""')
      case $pst in active | failed | crashed) break ;; esac
      sleep 3
    done
    PHOST=$(api GET "/services/$S/domains?environment=$PENV" | json 'd[0]["hostname"] if d else ""')
    body=""
    for _ in $(seq 1 10); do
      body=$(curl -s --resolve "$PHOST:80:127.0.0.1" "http://$PHOST/")
      [ "$body" = "pr $STAMP" ] && break
      sleep 1
    done
    [ "$body" = "pr $STAMP" ] && ok "the preview runs the pull request's branch on its own domain" || fail "the preview answers: $body ($pst)"
    comment=""
    for _ in $(seq 1 15); do
      comment=$(curl -sf "${H[@]}" "$GAPI/repos/servera/$REPO/issues/$PR/comments" | json '" ".join(c["body"] for c in d)')
      [[ $comment == *"Servera preview"*"$PHOST"* ]] && break
      sleep 2
    done
    [[ $comment == *"Servera preview"*"$PHOST"* ]] && ok "Servera's comment on the pull request links the preview" || fail "comment: ${comment:0:200}"
    curl -sf "${H[@]}" -X PATCH "$GAPI/repos/servera/$REPO/pulls/$PR" -d '{"state":"closed"}' >/dev/null
    gone=""
    for _ in $(seq 1 40); do
      gone=$(api GET "/projects/$P/previews" | json "sum(1 for p in d['previews'] if p['number']==$PR)")
      [ "$gone" = 0 ] && break
      sleep 2
    done
    envs=$(api GET "/projects/$P" | json "sum(1 for e in d['environments'] if e['id']=='$PENV')")
    [ "$gone" = 0 ] && [ "$envs" = 0 ] && ok "closing the pull request deleted the preview and its environment" || fail "the preview stayed ($gone, $envs)"
    closed=$(curl -sf "${H[@]}" "$GAPI/repos/servera/$REPO/issues/$PR/comments" | json '" ".join(c["body"] for c in d)')
    [[ $closed == *"was closed"* ]] && ok "and the comment says so" || fail "the comment after closing: ${closed:0:200}"
  fi
  api PUT "/projects/$P/previews" '{"enabled":false}' >/dev/null

  step "$kind: Wait for CI"
  CFG=$(api GET "/services/$S/config?environment=$E" | python3 -c "import sys,json; d=json.load(sys.stdin); d['source']['waitForCI']=True; print(json.dumps(d))")
  api PUT "/services/$S/config?environment=$E" "$CFG" >/dev/null
  ci_push() { # ci_push TEXT: pushes a commit and prints its sha
    (cd "$SRC" && echo "$1" >index.html && git commit -qam "$1" && git push -q "http://servera:$TOKEN@127.0.0.1:$PORT/servera/$REPO.git" main && git rev-parse HEAD)
  }
  ci_status() { curl -sf "${H[@]}" -X POST "$GAPI/repos/servera/$REPO/statuses/$1" -d "{\"state\":\"$2\",\"context\":\"ci/test\"}" >/dev/null; }
  answers() { # answers TEXT: the app answers TEXT within ten seconds
    for _ in $(seq 1 20); do
      [ "$(curl -s --resolve "$HOST:80:127.0.0.1" "http://$HOST/")" = "$1" ] && return 0
      sleep 0.5
    done
    return 1
  }
  dep_of() { api GET "/services/$S/deployments?environment=$E" | json "next(((x['status'], x.get('statusDetail','')) for x in d if x['source'].get('commit')=='$1'), ('', ''))"; }
  SHA=$(ci_push "v4 $STAMP")
  ci_status "$SHA" pending
  st=""
  for _ in $(seq 1 20); do
    st=$(dep_of "$SHA")
    [[ $st == *waiting* ]] && break
    sleep 1
  done
  sleep 5
  st=$(dep_of "$SHA")
  [[ $st == *"'waiting'"*"ci/test"* ]] && ok "the push waits for its CI: $st" || fail "the push did not wait for CI: $st"
  ci_status "$SHA" success
  for _ in $(seq 1 60); do
    st=$(dep_of "$SHA")
    [[ $st == *"'active'"* ]] && break
    sleep 2
  done
  [[ $st == *"'active'"* ]] && answers "v4 $STAMP" && ok "CI passed: the push deployed" || fail "after CI passed: $st"
  SHA=$(ci_push "v5 $STAMP")
  sleep 3
  ci_status "$SHA" failure
  for _ in $(seq 1 30); do
    st=$(dep_of "$SHA")
    [[ $st == *"'skipped'"* ]] && break
    sleep 2
  done
  [[ $st == *"'skipped'"*"CI failed: ci/test"* ]] && answers "v4 $STAMP" && ok "CI failed: the push was skipped, v4 still runs" || fail "after CI failed: $st"
  SHA=$(ci_push "v6 $STAMP")
  ci_status "$SHA" pending
  for _ in $(seq 1 30); do
    st=$(dep_of "$SHA")
    [[ $st == *"'waiting'"*"ci/test"* ]] && break
    sleep 1
  done
  [[ $st == *"'waiting'"*"ci/test"* ]] && ok "the push is waiting before service deletion" || fail "the push did not wait for CI: $st"
  api DELETE "/services/$S" '{"confirmName":"web"}' >/dev/null
  st=$(psql -c "SELECT status, finished_at IS NOT NULL FROM deployments WHERE service_id='$S' AND environment_id='$E' AND source->>'commit'='$SHA'")
  [ "$st" = 'removed|t' ] && ok "deleting the service removed its waiting deployment" || fail "after deleting the service: $st"

  step "$kind: what is refused"
  BODYP='{"ref":"refs/heads/main","after":"'"$SHA"'","repository":{"full_name":"servera/'"$REPO"'"}}'
  [ "$(curl -s -o /dev/null -w '%{http_code}' -X POST "$URL/api/v1/git/$CID/push" -H 'X-Gitea-Event: push' -H "X-Gitea-Signature: $(printf %064d 0)" -d "$BODYP")" = 401 ] && ok "a push not signed with the hook's secret is refused" || fail "an unsigned push was taken"
  RES2=$(api POST /projects "{\"name\":\"git $kind other $STAMP\",\"workspaceId\":\"$W2\"}")
  P2=$(echo "$RES2" | json 'd["project"]["id"]'); E2=$(echo "$RES2" | json 'd["environment"]["id"]'); PROJECTS+=("$P2")
  S2=$(api POST "/projects/$P2/services?environment=$E2" "{\"name\":\"web\",\"source\":{\"type\":\"repo\",\"repo\":\"$CLONE\",\"branch\":\"main\"},\"deploy\":true}" | json 'd["id"]')
  for _ in $(seq 1 60); do
    st2=$(api GET "/services/$S2/deployments?environment=$E2" | json 'd[0]["status"] if d else ""')
    case $st2 in active | failed | crashed) break ;; esac
    sleep 3
  done
  why=$(api GET "/services/$S2/deployments?environment=$E2" | json 'd[0].get("statusDetail","")')
  [ "$st2" = failed ] && [[ $why == *"Settings → Git"* ]] && ok "a workspace not given the connection cannot build the repository, nor reach its server over plain HTTP" || fail "the other workspace's build: $st2 ($why)"

  step "$kind: removing the connection"
  [ "$(code DELETE "/git/connections/$CID")" = 204 ] && ok "removed" || fail "removing the connection failed"
  CONNS=("${CONNS[@]/$CID/}")
  [ "$(curl -sf "${H[@]}" "$GAPI/repos/servera/$REPO/hooks" | json 'len(d)')" = 0 ] && ok "its webhook went with it" || fail "the webhook stayed"
  [ "$(psql -c "SELECT count(*) FROM github_access WHERE account LIKE 'gitea:$CID'")" = 0 ] && ok "and the workspace's grant" || fail "the grant stayed"
done

if [ "$FAILED" = 0 ]; then printf '\n\033[1;32mGit providers passed.\033[0m\n'; else printf '\n\033[1;31mGit providers failed.\033[0m\n'; exit 1; fi
