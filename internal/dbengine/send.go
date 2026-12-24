package dbengine

import "fmt"

// What counts every table or collection of a database: a line of its name, a tab and how much it holds.
// The two for SQL stand in double quotes of a shell, the one for MongoDB in single ones.
const (
	PostgresCounts = `select format('%I.%I', n.nspname, c.relname), (xpath('/row/c/text()', query_to_xml(format('select count(*) as c from only %I.%I', n.nspname, c.relname), false, true, '')))[1]::text from pg_class c join pg_namespace n on n.oid = c.relnamespace where c.relkind = 'r' and n.nspname !~ '^pg_' and n.nspname <> 'information_schema' order by 1`
	// MySQLCounts makes the query that counts. $system are the schemas it leaves out.
	MySQLCounts = `SET SESSION group_concat_max_len = 67108864; SELECT GROUP_CONCAT(CONCAT('SELECT ', QUOTE(CONCAT(table_schema, '.', table_name)), ', COUNT(*) FROM ', CHAR(96), REPLACE(table_schema, CHAR(96), CONCAT(CHAR(96), CHAR(96))), CHAR(96), '.', CHAR(96), REPLACE(table_name, CHAR(96), CONCAT(CHAR(96), CHAR(96))), CHAR(96)) ORDER BY table_schema, table_name SEPARATOR ' UNION ALL ') FROM information_schema.tables WHERE table_type = 'BASE TABLE' AND table_schema NOT IN ($system)`
	MongoCounts = `db.getMongo().getDBNames().filter(function (d) { return ["admin", "local", "config"].indexOf(d) < 0 }).forEach(function (d) { var x = db.getSiblingDB(d); x.getCollectionNames().filter(function (c) { return c.indexOf("system.") !== 0 }).forEach(function (c) { print(d + "." + c + "\t" + x.getCollection(c).countDocuments({})) }) })`
)

// PostgresRoles is the rest of a pipe that takes roles over from what pg_dumpall wrote: CREATE ROLE only
// where the role is missing. A membership is granted by the connecting user: who granted it on the source
// may be no superuser here, or not exist.
const PostgresRoles = `grep -E '^(CREATE ROLE|ALTER ROLE|GRANT|COMMENT ON ROLE)' \
  | sed -E -e 's/^CREATE ROLE (.*);$/DO $$BEGIN CREATE ROLE \1; EXCEPTION WHEN duplicate_object THEN NULL; END$$;/' \
    -e 's/^(GRANT .*) GRANTED BY ("([^"]|"")*"|[^" ;]+);$/\1;/'`

// Dump is a script for a shell in the container of a database that runs somewhere else, with the
// variables of its official image: it writes all of the data to stdout, for the agent's LoadDump, and
// then on stderr what the data was, beside what its tools say, in lines of "count<TAB>name<TAB>number" and
// "warn<TAB>text". Shell is the one it is written for.
func Dump(engine string) (shell, script string, err error) {
	switch engine {
	case Postgres:
		return "bash", postgresDump, nil
	case MySQL:
		return "bash", mysqlDump, nil
	case Mongo:
		return "bash", mongoDump, nil
	case Redis:
		return "sh", redisDump, nil
	}
	return "", "", fmt.Errorf("the data of %q cannot be sent", engine)
}

// postgresDump signs in over the container's own socket, which the image trusts. The roles come first,
// each made only where it is missing and with its password; where they cannot be read, the data comes
// without owners and grants.
const postgresDump = `set -e -o pipefail
export PGPASSWORD="${POSTGRES_PASSWORD:-}"
u="${POSTGRES_USER:-postgres}"; d="${POSTGRES_DB:-$u}"
roles=$(pg_dumpall -U "$u" -l "$d" --roles-only 2>/dev/null || true)
own=""; if [ -z "$roles" ]; then own="--no-owner --no-privileges"; fi
roles=$(printf '%s\n' "$roles" | grep -v -E "^(CREATE|ALTER) ROLE \"?$u\"?( |;)" | ` + PostgresRoles + ` || true)
{ printf '%s\n' "$roles"; pg_dump -U "$u" -d "$d" --format=plain $own; } | gzip -1
q="` + PostgresCounts + `"
{ PGOPTIONS='-c statement_timeout=300000' psql -U "$u" -d "$d" -X -At -F "$(printf '\t')" -c "$q" | sed 's/^/count\t/'
  psql -U "$u" -d "$d" -X -At -c "select 'warn' || chr(9) || 'Other databases on the same server do not come over: ' || string_agg(datname, ', ' order by datname) from pg_database where not datistemplate and datname <> 'postgres' and datname <> current_database() having count(*) > 0"
} >&2 2>/dev/null || true
`

// mysqlModes leaves out of a dump the one mode that MySQL 5.7 has by default and writes before each
// trigger, routine and event, and that MySQL 8 refuses.
const mysqlModes = `LC_ALL=C sed -E '/^\/\*!50003 SET sql_mode /{s/,NO_AUTO_CREATE_USER//;s/NO_AUTO_CREATE_USER,?//;}'`

// MySQLAccounts is the line of a dump after which the accounts come. A version that does not know how one
// signs in must not lose the data over it, so the agent loads them apart, each on its own.
const MySQLAccounts = "-- servera: accounts"

// mysqlDump takes every database but the system's own, then the accounts with their passwords (as they
// are kept, hashed) and rights. Of the account that the service here has too, only the rights come: its
// password is a setting there. Rights on everything come one by one, as versions differ in them.
const mysqlDump = `set -e -o pipefail
MYSQL=` + MySQLClient + `; MYSQLDUMP=$(command -v mysqldump || command -v mariadb-dump)
pw="${MYSQL_ROOT_PASSWORD:-${MARIADB_ROOT_PASSWORD:-}}"
f="${MYSQL_ROOT_PASSWORD_FILE:-${MARIADB_ROOT_PASSWORD_FILE:-}}"; if [ -z "$pw" ] && [ -n "$f" ]; then pw=$(cat "$f"); fi
export MYSQL_PWD="$pw"
ask() { "$MYSQL" -u root -N -B -r -e "$1"; }
system="'mysql','sys','information_schema','performance_schema'"
list=$(ask "SELECT schema_name FROM information_schema.schemata WHERE schema_name NOT IN ($system) ORDER BY 1")
if [ -z "$list" ]; then echo "it has no databases to copy" >&2; exit 1; fi
mapfile -t dbs <<<"$list"
gtid=(); if ! "$MYSQL" --version | grep -qi mariadb; then gtid=(--set-gtid-purged=OFF); fi
accounts() {
  local own="${MYSQL_USER:-${MARIADB_USER:-root}}" person="" roles="" hex="SET print_identified_with_as_hex = 1;" names a made g
  local system="'root', '', 'mysql.sys', 'mysql.session', 'mysql.infoschema', 'mariadb.sys', 'healthcheck', 'PUBLIC', '` + Reader + `'"
  own="'${own//\'/\'\'}'"
  if "$MYSQL" --version | grep -qi mariadb; then
    person="AND is_role <> 'Y'"
    roles=$(ask "SELECT CONCAT(CHAR(96), REPLACE(user, CHAR(96), CONCAT(CHAR(96), CHAR(96))), CHAR(96)) FROM mysql.user WHERE is_role = 'Y' AND user NOT IN ($system)")
  fi
  ask "$hex" 2>/dev/null || hex=""
  names=$(ask "SELECT CONCAT(QUOTE(user), '@', QUOTE(host)) FROM mysql.user WHERE user NOT IN ($system) $person AND NOT (user = $own AND host = '%') ORDER BY 1")
  echo '` + MySQLAccounts + `'
  echo "SET SESSION sql_log_bin = 0;"
  while IFS= read -r a; do [ -z "$a" ] || printf 'DROP ROLE IF EXISTS %s;\nCREATE ROLE %s;\n' "$a" "$a"; done <<<"$roles"
  local later=()
  while IFS= read -r a; do
    [ -n "$a" ] || continue
    if ! made=$(ask "$hex SHOW CREATE USER $a" 2>/dev/null); then
      printf 'warn\tThe account %s is not copied. Create it on this database if an app signs in with it.\n' "$a" >&2; continue
    fi
    if [[ $made =~ ^(.*)\ DEFAULT\ ROLE\ (.*)\ REQUIRE\ ((NONE|SSL|X509|SUBJECT|ISSUER|CIPHER).*)$ ]]; then # the roles may come after it
      made="${BASH_REMATCH[1]} REQUIRE ${BASH_REMATCH[3]}"; later+=("SET DEFAULT ROLE ${BASH_REMATCH[2]} TO $a;")
    fi
    printf -- '-- account %s\nDROP USER IF EXISTS %s;\nCREATE USER IF NOT EXISTS%s;\n' "$a" "$a" "${made#CREATE USER}"
  done <<<"$names"
  if [ "$own" != "'root'" ]; then names="$names"$'\n'"$own@'%'"; fi
  while IFS= read -r a; do
    [ -n "$a" ] || continue
    ask "SHOW GRANTS FOR $a" 2>/dev/null | sed -E "s/ IDENTIFIED BY PASSWORD '[^']*'//" | while IFS= read -r g; do
      case "$g" in
        "GRANT "*" ON *.* TO "*)
          made=" ON *.* TO ${g#* ON \*.\* TO }"; g="${g%% ON \*.\* TO *}"
          printf '%s\n' "${g#GRANT }" | tr ',' '\n' | sed 's/^ *//' | while IFS= read -r g; do printf 'GRANT %s%s;\n' "$g" "$made"; done ;;
        *) printf '%s;\n' "$g" ;;
      esac
    done
  done <<<"$roles"$'\n'"$names"
  printf '%s\n' "${later[@]}"
}
{ "$MYSQLDUMP" -u root --single-transaction --routines --triggers --events --hex-blob --max-allowed-packet=1G "${gtid[@]}" --databases "${dbs[@]}" | ` + mysqlModes + `; accounts || true; } | gzip -1
q="` + MySQLCounts + `"
{ uq=$(ask "$q"); if [ -n "$uq" ] && [ "$uq" != NULL ]; then ask "$uq" | sed 's/^/count\t/'; fi
} >&2 2>/dev/null || true
`

const mongoDump = `set -e -o pipefail
u="${MONGO_INITDB_ROOT_USERNAME:-}"; pw="${MONGO_INITDB_ROOT_PASSWORD:-}"
if [ -z "$u" ] && [ -n "${MONGO_INITDB_ROOT_USERNAME_FILE:-}" ]; then u=$(cat "$MONGO_INITDB_ROOT_USERNAME_FILE"); pw=$(cat "$MONGO_INITDB_ROOT_PASSWORD_FILE"); fi
auth=(); if [ -n "$u" ]; then auth=(-u "$u" -p "$pw" --authenticationDatabase admin); fi
mongodump --archive --gzip "${auth[@]}"
js='` + MongoCounts + `'
{ sh="$(command -v mongosh || command -v mongo)"
  "$sh" --quiet "${auth[@]}" --eval "$js" | grep "$(printf '\t')" | sed 's/^/count\t/'
  command -v mongosh >/dev/null && exit 0 # its accounts come along (the agent's mongoLoadScript)
  js='const own = "admin.'"$u"'"; const others = db.getSiblingDB("admin").system.users.find().toArray().map(x => x._id).filter(x => x !== own); if (others.length) print("warn\tAccounts other than its own are not copied: " + others.join(", ") + ". Create them on this database if an app signs in with them.")'
  "$sh" --quiet "${auth[@]}" --eval "$js" | grep "$(printf '^warn\t')"
} >&2 2>/dev/null || true
`

// redisDump has the server write its data to a file first: one that is cut short must fail.
const redisDump = `f=/tmp/servera-copy.rdb; cli=` + RedisClient + `
if [ -n "${REDIS_PASSWORD:-}" ]; then export REDISCLI_AUTH="$REDIS_PASSWORD"; fi
trap 'rm -f "$f"' EXIT
said=$("$cli" --rdb "$f" 2>&1) && [ -s "$f" ] || { echo "$said" | tail -n 1 >&2; exit 1; }
gzip -1 <"$f" || exit 1
printf 'count\tkeys\t%s\n' "$("$cli" dbsize)" >&2
`
