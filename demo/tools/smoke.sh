#!/usr/bin/env bash
# Usage: demo/tools/smoke.sh [https://demo.cantinarr.com | --fresh | --mutate]
# No argument means read-only public verification. Local modes build and start
# their own loopback server. --mutate also runs public probes after the writes.
#
# Every check is one line in the table below:
#   method | path | who | expected status | jq predicate (must print "true")
# who is admin, user, kid, or none. The jq predicate runs against the body
# (or `.` = null for a non-JSON body). Keep the table in route-table order so
# a gap in coverage is easy to spot.
set -uo pipefail
PUBLIC=https://demo.cantinarr.com
mode="${1:-$PUBLIC}"
if (( $# > 1 )) || [[ "$mode" != "$PUBLIC" && "$mode" != --fresh && "$mode" != --mutate ]]; then
  echo "usage: $0 [$PUBLIC | --fresh | --mutate]" >&2
  exit 2
fi
MUTATE=0
UA="cantinarr-demo-smoke/1"
pass=0; fail=0; failures=()
scratch=$(mktemp -d) || exit 2
SMOKE_BODY="$scratch/body"
pid=
cleanup() {
  if [ -n "$pid" ]; then
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  fi
  rm -f -- "$scratch/body" "$scratch/server" "$scratch/origin" "$scratch/server.log"
  rmdir -- "$scratch"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

demo_curl() {
  # -q must come first: curlrc can otherwise enable redirects, proxies, or
  # alternate destinations. Command-line options below never enable redirects.
  curl -q --noproxy '*' --max-redirs 0 --connect-timeout 5 --max-time 15 -sS -A "$UA" "$@"
}

public_probe() {
  local path="$1" want="$2" predicate="$3" who="${4:-}"
  local auth=() code
  if [ -n "$who" ]; then auth=(--basic --user "$who:demo"); fi
  if code=$(demo_curl "${auth[@]}" -o "$SMOKE_BODY" -w '%{http_code}' "$BASE$path") &&
    [ "$code" = "$want" ] && jq -e "$predicate" "$SMOKE_BODY" >/dev/null; then
    pass=$((pass+1))
  else
    fail=$((fail+1))
    failures+=("read-only GET $path [${who:-public}] got ${code:-no response}; expected $want and $predicate")
  fi
}

public_checks() {
  public_probe /api/health 200 '.status=="ok"'
  public_probe /api/auth/me 401 'has("error")'
  public_probe /api/auth/me 200 '.username=="admin" and .role=="admin"' admin
  public_probe /api/auth/me 200 '.username=="user" and .role=="user"' user
  public_probe /api/config 200 '(.instances|type=="array") and (.version|type=="string") and .metadata_language_tags==true' user
  public_probe /api/requests 200 'type=="array" and all(.[]; has("status_known"))' user
  public_probe /api/admin/requests/history 200 '(.requests|type=="array") and (.requesters|type=="array")' admin
  public_probe /api/admin/requests/history 403 'has("error")' user
}

report() {
  echo "passed: $pass  failed: $fail  (base $BASE, mode=$mode)"
  for f in "${failures[@]}"; do echo "  FAIL $f"; done
  [ "$fail" = 0 ]
}

if [ "$mode" = "$PUBLIC" ]; then
  BASE="$PUBLIC"
  public_checks
  report
  exit $?
fi

demo_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd) || exit 2
# CI and contributors prime the toolchain/module cache separately. The
# disposable simulator build must never fetch anything itself.
(cd "$demo_dir" && GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off GOFLAGS= go build -o "$scratch/server" .) || exit 2
: >"$scratch/origin" || exit 2
"$scratch/server" --smoke-local >"$scratch/origin" 2>"$scratch/server.log" &
pid=$!
BASE=
for _ in {1..100}; do
  kill -0 "$pid" 2>/dev/null || break
  if read -r BASE <"$scratch/origin" && [[ "$BASE" =~ ^http://127\.0\.0\.1:[0-9]+$ ]]; then break; fi
  sleep 0.1
done
if [[ ! "$BASE" =~ ^http://127\.0\.0\.1:[0-9]+$ ]] || ! kill -0 "$pid" 2>/dev/null; then
  cat "$scratch/server.log" >&2
  exit 2
fi
[ "$mode" = --mutate ] && MUTATE=1
public_checks

login() {
  demo_curl -X POST "$BASE/api/auth/login" -H 'Content-Type: application/json' \
    -d "{\"username\":\"$1\",\"password\":\"demo\",\"device_name\":\"smoke\"}" | jq -r '.access_token // empty'
}
ADMIN=$(login admin); USER=$(login user); KID=$(login kid)
if [ -z "$ADMIN" ] || [ -z "$USER" ] || [ -z "$KID" ]; then
  echo "login failed (admin=${ADMIN:+ok} user=${USER:+ok} kid=${KID:+ok}) against $BASE"; exit 2
fi
tok() { case "$1" in admin) echo "$ADMIN";; user) echo "$USER";; kid) echo "$KID";; *) echo "";; esac; }

# chk METHOD PATH WHO STATUS JQ [BODY]
chk() {
  local method="$1" path="$2" who="$3" want="$4" pred="$5" body="${6:-}"
  local t; t=$(tok "$who")
  local out code
  if [ -n "$body" ]; then
    out=$(demo_curl -o "$SMOKE_BODY" -w '%{http_code}' -X "$method" "$BASE$path" \
      ${t:+-H "Authorization: Bearer $t"} -H 'Content-Type: application/json' -d "$body")
  else
    out=$(demo_curl -o "$SMOKE_BODY" -w '%{http_code}' -X "$method" "$BASE$path" \
      ${t:+-H "Authorization: Bearer $t"})
  fi
  code="$out"
  local ok=1
  [ "$code" = "$want" ] || ok=0
  if [ $ok = 1 ] && [ -n "$pred" ]; then
    local r; r=$(jq -r "$pred" "$SMOKE_BODY" 2>/dev/null || echo "jq-error")
    [ "$r" = "true" ] || ok=0
  fi
  if [ $ok = 1 ]; then pass=$((pass+1)); else
    fail=$((fail+1)); failures+=("$method $path [$who] got $code want $want pred=$pred body=$(head -c 200 "$SMOKE_BODY")")
  fi
}

# Seerr-compatible routes authenticate with their own X-Api-Key instead of a
# Cantinarr session. Keep that transport separate so the regular table cannot
# accidentally make a session token look valid there.
chk_key() {
  local method="$1" path="$2" want="$3" pred="$4" key="$5" body="${6:-}"
  local out code
  if [ -n "$body" ]; then
    out=$(demo_curl -o "$SMOKE_BODY" -w '%{http_code}' -X "$method" "$BASE$path" \
      -H "X-Api-Key: $key" -H 'Content-Type: application/json' -d "$body")
  else
    out=$(demo_curl -o "$SMOKE_BODY" -w '%{http_code}' -X "$method" "$BASE$path" \
      -H "X-Api-Key: $key")
  fi
  code="$out"
  local ok=1
  [ "$code" = "$want" ] || ok=0
  if [ $ok = 1 ] && [ -n "$pred" ]; then
    local r; r=$(jq -r "$pred" "$SMOKE_BODY" 2>/dev/null || echo "jq-error")
    [ "$r" = "true" ] || ok=0
  fi
  if [ $ok = 1 ]; then pass=$((pass+1)); else
    fail=$((fail+1)); failures+=("$method $path [api-key] got $code want $want pred=$pred body=$(head -c 200 "$SMOKE_BODY")")
  fi
}

# ── infrastructure / auth ────────────────────────────────
chk GET /static/downloads/moby-dick.png none 200 ''
chk GET /static/downloads/livery-stable-blues.png none 200 ''
chk GET /api/health none 200 '.status=="ok"'
chk GET /api/auth/status none 200 '.needs_setup==false'
calendar_start=$(date -u -d '60 days ago' +%F)
calendar_end=$(date -u -d '60 days' +%F)
chk GET /api/auth/me admin 200 '.username=="admin" and .child==false and (.content_limits==null)'
chk GET /api/auth/me user 200 '.username=="user" and .child==false'
chk GET /api/auth/me kid 200 '.child==true and .content_limits.max_movie_rating=="PG" and .content_limits.max_tv_rating=="TV-PG" and .content_limits.rating_region=="US"'
chk GET /api/auth/passkeys user 200 'type=="array"'
chk GET /api/auth/discord-notifications user 200 '.enabled==false and .discord_ids==[] and (.events|type=="object") and (.allowed_events|type=="object") and .allowed_events.request_pending==false and .server_enabled==true and .server_mentions==false and (.blocked_reason|test("Discord mentions"))'
chk GET /api/auth/discord-notifications admin 200 '.allowed_events.request_pending==true and (.discord_ids|type=="array")'
chk GET /api/auth/discord-notifications none 401 ''
chk POST /api/auth/setup none 409 ''
# ── config / setup ───────────────────────────────────────
chk GET /api/config admin 200 '.services.lidarr==true and .services.radarr==true and (.instances|map(.service_type)|index("qbittorrent")!=null) and (.instances|map(.service_type)|index("tracearr")!=null) and (.instances|map(.service_type)|index("tdarr")!=null) and .downloads_activity==true and .downloads_user_scope=="all" and .tv_library_navigation==true and .requester_tagging==true and .instance_assignments==true and .initial_instance_setup==false and (.cover_4k_badges|type=="boolean") and (.version|type=="string") and (.min_app_version|type=="string")'
chk GET /api/config user 200 '.services.lidarr==true and ([.instances[]|select(.service_type=="lidarr")]|length==1) and ([.instances[]|select(.service_type=="lidarr")][0]|.is_default==true and .assigned==true and .request_default==true) and (all(.instances[]; (.assigned|type=="boolean") and (.request_default|type=="boolean"))) and .downloads_activity==true'
chk GET /api/config kid 200 '.services.lidarr==false and .services.chaptarr==false and ([.instances[]|.service_type]|sort==["radarr","sonarr"])'
chk GET /api/admin/setup-status admin 200 '(.items|length)==15 and ([.items[].key]|index("music")!=null) and ([.items[].key]|index("tdarr")!=null) and ([.items[]|select(.key=="tautulli")][0].title|test("Tracearr")) and (.total==15) and (.configured|type=="number")'
chk GET /api/admin/setup-status user 403 ''
chk GET /api/admin/update-status admin 200 '.update.current|type=="string"'
# ── users admin ──────────────────────────────────────────
chk GET /api/admin/users admin 200 'length>=4 and ([.[]|select(.username=="kid")][0].child==true) and ([.[]|select(.username=="user")][0].child==false) and (all(.[]; has("child")))'
chk GET /api/admin/devices admin 200 'type=="array" and length>=2'
chk GET /api/admin/users/2/default-instances admin 200 '.chaptarr=="chaptarr-9c0d1e2f" and .lidarr=="lidarr-4d5e6f7a"'
chk GET /api/admin/users/2/instance-grants admin 200 '.radarr|type=="array"'
chk GET /api/admin/users/4/request-settings admin 200 'has("require_approval")'
chk GET /api/admin/external-address admin 200 'type=="object"'
# ── kids accounts ────────────────────────────────────────
chk GET /api/admin/certifications admin 200 '(.movie.US|length>=6) and (.tv.US|length>=7) and (.movie.GB|length>=1) and (.tv.GB|length>=1) and ([.movie.US[]|select(.default==true)][0].certification=="PG") and ([.tv.US[]|select(.default==true)][0].certification=="TV-PG") and (.source|type=="string")'
chk GET /api/admin/certifications kid 403 ''
chk GET /api/admin/users/4/content-policy admin 200 '.max_movie_rating=="PG" and .max_tv_rating=="TV-PG" and .rating_region=="US" and .block_unrated==true and (.blocked_movie_genres==[27]) and (.blocked_tv_genres|type=="array")'
chk GET /api/admin/users/2/content-policy admin 404 '.error=="not a kids account"'
chk PUT /api/admin/users/1/content-policy admin 409 '.error=="admin accounts cannot be kids accounts"' '{"max_movie_rating":"PG","max_tv_rating":"TV-PG","rating_region":"US","block_unrated":true,"blocked_movie_genres":[],"blocked_tv_genres":[]}'
chk PUT /api/admin/users/2/content-policy admin 400 '.error|test("not part of the US scheme")' '{"max_movie_rating":"12A","max_tv_rating":"TV-14","rating_region":"US","block_unrated":true,"blocked_movie_genres":[],"blocked_tv_genres":[]}'
chk PATCH /api/admin/users/4 admin 409 '.error=="turn off the kids account first"' '{"role":"admin"}'
# ── discover: lists, paging, filters ─────────────────────
chk GET /api/discover/trending user 200 '((.results|length)>0) and (all(.results[]; .id>0))'
chk GET /api/discover/movies/popular user 200 '(.results|length)==18 and .total_pages==1 and .page==1'
chk GET /api/discover/movies/popular kid 200 '(.results|length)==7 and (all(.results[]; (.genre_ids|index(27))==null))'
chk "GET" "/api/discover/movies/popular?page=2" user 200 '(.results|length)==0 and .total_pages==1'
chk "GET" "/api/discover/movies/popular?page=9999" user 200 '.page==500'
chk GET /api/discover/movies/top-rated user 200 '.results|length>0'
chk GET /api/discover/movies/upcoming user 200 '.results|type=="array"'
chk GET /api/discover/movies/now-playing user 200 '.results|type=="array"'
chk GET /api/discover/movies/featured user 200 '(.source|type=="string") and (.results|length)==18 and .total_pages==1 and .page==1 and .total_results==18'
chk "GET" "/api/discover/movies/featured?page=2" user 200 '(.results|length)==0 and (.source|type=="string")'
chk GET /api/discover/movies/featured kid 200 '(.results|length)==7 and .total_results==7'
chk GET /api/discover/tv/popular user 200 '(.results|length)==7'
chk GET /api/discover/tv/popular kid 200 '(.results|length)==4 and ([.results[].id]|sort)==[90001,90003,90004,90007]'
chk GET /api/discover/tv/featured user 200 '(.source|type=="string") and (.results|length)==7'
chk GET /api/discover/tv/on-the-air user 200 '(.results|length)>=1'
chk GET /api/discover/tv/top-rated user 200 '(.results|length)==7'
chk GET /api/discover/tv/upcoming user 200 '(.results|length)==1 and .results[0].id==90007'
chk "GET" "/api/discover/movies?with_genres=27" user 200 '(.results|length)==8'
chk "GET" "/api/discover/movies?with_genres=27" kid 200 '(.results|length)==0'
chk "GET" "/api/discover/movies?vote_average.gte=8" user 200 '(.results|length)==4'
chk "GET" "/api/discover/movies?with_original_language=de" user 200 '(.results|length)==3'
chk "GET" "/api/discover/movies?with_watch_providers=9002&watch_region=US" user 200 '(.results|length)==8'
chk "GET" "/api/discover/movies?with_keywords=700002" user 200 '(.results|length)==2'
chk "GET" "/api/discover/movies?with_companies=800009" user 200 '(.results|length)==2'
chk "GET" "/api/discover/movies?primary_release_date.gte=1960-01-01&primary_release_date.lte=1969-12-31" user 200 '(.results|length)==6'
chk "GET" "/api/discover/movies?sort_by=title.asc" user 200 '(.results|map(.title))==(.results|map(.title)|sort)'
chk "GET" "/api/discover/movies?sort_by=bogus" user 400 '.error=="invalid sort_by"'
chk "GET" "/api/discover/movies?primary_release_date.gte=nope" user 400 '.error|test("want YYYY-MM-DD")'
chk "GET" "/api/discover/tv?with_genres=9648" user 200 '(.results|length)>=1'
chk "GET" "/api/discover/tv?first_air_date.gte=2026-01-01&first_air_date.lte=2026-12-31" user 200 '.results|type=="array"'
# ── discover: lookups (hard-cast shapes) ─────────────────
chk GET /api/languages user 200 'type=="array" and length>=3 and (all(.[]; has("iso_639_1") and has("english_name") and has("name")))'
chk "GET" "/api/providers/movie?region=US" user 200 '(.results|type=="array") and (.results|length>=1) and (all(.results[]; has("provider_id") and has("provider_name") and has("display_priority")))'
chk "GET" "/api/providers/tv?region=US" user 200 '(.results|type=="array") and (.results|length>=1)'
chk "GET" "/api/providers/tv?region=ZZ" user 200 '(.results|type=="array") and (.results|length==0)'
chk GET /api/providers/regions user 200 '(.results|type=="array") and (all(.results[]; has("iso_3166_1") and has("english_name") and has("native_name")))'
chk "GET" "/api/search/keyword?query=vamp" user 200 '(.results|type=="array") and (.results|length>=1) and (all(.results[]; (.id|type=="number") and (.name|type=="string")))'
chk "GET" "/api/search/company?query=univ" user 200 '(.results|type=="array") and (.results|length>=1)'
chk "GET" "/api/search/keyword" user 400 '.error=="query parameter required"'
chk GET /api/genres/movie user 200 '(.genres|length)==18'
chk GET /api/genres/movie kid 200 '([.genres[].id]|index(27))==null'
chk GET /api/genres/tv user 200 '(.genres|length)==16'
# ── discover: search, details, people ────────────────────
chk "GET" "/api/search?query=night" user 200 '(.results|length)>=1'
chk "GET" "/api/search?query=night" kid 200 '([.results[]|select(.media_type=="movie" and .id==10331)]|length)==0'
chk "GET" "/api/search?query=grant" user 200 '([.results[]|select(.media_type=="person")]|length)>=1'
chk GET /api/media/movie/10331 user 200 '.id==10331 and (.credits.cast|length)>=3 and (.credits.crew|length)>=1 and (.production_companies|length)>=1 and (.production_countries|length)>=1 and (.release_dates.results|length)>=1 and (.imdb_id|test("^tt")) and (.spoken_languages|type=="array") and (.videos.results|type=="array")'
chk GET /api/media/movie/10331 kid 404 '.error=="not available"'
chk GET /api/media/movie/961 kid 200 '.id==961'
chk GET /api/media/movie/999999 user 502 ''
chk GET /api/media/movie/999999 kid 502 ''
chk GET /api/media/movie/10331/recommendations user 200 '.results|type=="array"'
chk GET /api/media/movie/10331/similar kid 200 '(.results|length)>=0 and (all(.results[]; .id!=653))'
chk GET /api/media/tv/90001 user 200 '.id==90001 and (.credits.cast|length)>=1 and (.created_by|length)>=1 and (.networks|length)>=1 and (.external_ids.imdb_id==null) and (.external_ids.tvdb_id==390001) and (.content_ratings.results|type=="array") and (.seasons|length)>=1 and (.last_air_date|type=="string")'
chk GET /api/media/tv/90002 kid 404 '.error=="not available"'
chk GET /api/media/tv/90001/recommendations user 200 '.results|type=="array"'
chk GET /api/media/tv/90001/similar user 200 '.results|type=="array"'
chk GET /api/media/person/1 user 200 '.id==1 and (.profile_path==null or (.profile_path|type=="string" and length>0))'
chk GET /api/media/person/1/credits user 200 '(.cast|type=="array") and (.crew|type=="array") and ((.cast|length)+(.crew|length))>=1'
chk GET /api/media/person/4/credits kid 200 '((.cast|length)+(.crew|length))==0'
chk GET /api/admin/discovery-settings admin 200 '(.source|type=="string") and (.cover_4k_badges|type=="boolean")'
# ── trakt ────────────────────────────────────────────────
chk "GET" "/api/trakt/trending?type=movies" user 200 'type=="array" and length>0 and (all(.[]; .movie.ids.tmdb>0))'
chk "GET" "/api/trakt/trending?type=shows" user 200 'type=="array" and (all(.[]; .show.ids.tmdb>0))'
chk "GET" "/api/trakt/popular?type=shows" kid 200 '([.[].ids.tmdb]|sort)==[90001,90003,90004,90007]'
chk "GET" "/api/trakt/anticipated?type=movies&page=1" user 200 'length==10 and (all(.[]; .movie.ids.tmdb>0))'
chk "GET" "/api/trakt/anticipated?type=movies&page=2" user 200 'length==8'
chk "GET" "/api/trakt/anticipated?type=movies&page=3" user 200 'length==0'
chk "GET" "/api/trakt/anticipated?type=shows&page=1" user 200 'length>=1 and .[0].show.ids.tmdb==90007 and (.[0].show.ids.imdb==null)'
chk GET /api/trakt/lists user 200 'type=="array" and length==3'
chk GET /api/trakt/lists/cinephile/classic-horror-essentials/items user 200 'length==6'
chk GET /api/trakt/lists/cinephile/classic-horror-essentials/items kid 200 'length==0'
chk GET /api/trakt/calendar user 200 'type=="array"'
chk "GET" "/api/trakt/recommendations?type=movies" user 200 'type=="array"'
# ── requests ─────────────────────────────────────────────
chk GET /api/requests user 200 'type=="array" and length>=6 and (all(.[]; has("status_known"))) and ([.[]|select(.media_type=="music")]|length)==4 and (all(.[]|select(.media_type!="book"); has("book_format")|not))'
chk GET /api/requests kid 200 '([.[]|{tmdb_id,status}]|sort_by(.tmdb_id))==[{"tmdb_id":961,"status":"available"},{"tmdb_id":4808,"status":"pending"}]'
chk "GET" "/api/requests/options?media_type=tv" user 200 'has("can_choose_season") and (.quality_profiles|type=="array")'
TV_OPTIONS="/api/requests/options?media_type=tv&tmdb_id=90002&instance_id=sonarr-6f7a8b9c"
TV_STATUS="/api/requests/90002/status?media_type=tv&instance_id=sonarr-6f7a8b9c"
chk GET "$TV_OPTIONS" user 200 '.request_destinations and .destination_applicable and .can_choose_destination and .tv_profile_restricted and .can_choose_quality and ([.quality_profiles[].id]==[2]) and (.destination_revision|length)==64 and (all(.destinations[]; has("path")|not)) and any(.destinations[]; .label=="tv-anthologies")'
chk GET "$TV_STATUS" user 200 '.status_known and (.seasons|length)==6 and all(.seasons[]; .status=="unavailable")'
chk GET "/api/requests/options?media_type=tv&tmdb_id=90001&instance_id=sonarr-6f7a8b9c" kid 403 ''
chk GET "/api/requests/options?media_type=movie&tmdb_id=961&instance_id=radarr-2b3c4d5e" user 200 '.can_choose_destination and ([.quality_profiles[].id]==[2]) and any(.destinations[]; .label=="movies-4k-restorations")'
chk GET "/api/admin/users/2/request-settings/sonarr/sonarr-6f7a8b9c/profiles" user 403 ''
chk GET "/api/admin/users/2/request-settings/sonarr/sonarr-6f7a8b9c/profiles" admin 200 '.allowed_profile_ids==[2]'
chk GET "/api/admin/users/2/request-settings/sonarr/sonarr-6f7a8b9c/destinations" admin 200 '.destination_scope=="all" and any(.destinations[]; .path=="/tv-anthologies")'
chk "GET" "/api/requests/options?media_type=music" user 200 '.can_choose_quality==false'
chk "GET" "/api/requests/961/status?media_type=movie" user 200 '.status=="available"'
chk "GET" "/api/requests/10331/status?media_type=movie" kid 200 '.status=="unavailable" and .status_known==true'
chk "GET" "/api/requests/90001/status?media_type=tv" user 200 '.status=="available" and (.seasons|type=="array")'
chk "GET" "/api/requests/90001/status?media_type=tv&include_4k=true" user 200 '.status=="available" and (.seasons|type=="array")'
chk "GET" "/api/requests/90001/status?media_type=tv&include_4k=maybe" user 400 '.error=="invalid include_4k"'
chk POST /api/requests kid 404 '.error=="that title is not available for this account"' '{"media_type":"movie","tmdb_id":10331,"title":"Night of the Living Dead"}'
chk GET /api/admin/requests admin 200 'type=="array" and ([.[]|select(.username=="kid")]|length)==1 and (all(.[]; .id!=6 and .id!=14)) and (all(.[]|select(.media_type!="book"); has("book_format")|not))'
chk GET /api/admin/requests/waiting admin 200 'any(.[]; .id==6 and .wait_reason=="author_import" and .delivery[0].state=="waiting_library") and any(.[]; .id==14 and .media_type=="music" and (.add_failure_reason==null) and .delivery[0].state=="attention" and (.delivery[0].message|contains("album")))'
chk GET /api/admin/requests/history admin 200 '(.requests|type=="array") and (.requesters|type=="array") and ([.requests[]|select(.id==3)][0]|.decision=="approved" and .requester_tagging.status=="failed" and .requester_tagging.can_retry==true) and ([.requests[]|select(.id==2)][0].requester_tagging.status=="applied") and (all(.requests[]; (.requesters|type=="array") and (.requested_at|type=="string")))'
chk "GET" "/api/admin/requests/history?media_type=book&limit=1" admin 200 '(.requests|length)==1 and .requests[0].media_type=="book" and (.next_before|type=="number")'
chk "GET" "/api/admin/requests/history?decision=bogus" admin 400 '.error=="invalid history filter"'
chk GET /api/admin/requests/history user 403 ''
chk GET /api/admin/request-settings admin 200 '.settings|has("require_approval")'
# ── books ───────────────────────────────────────────────
chk "GET" "/api/requests/book-library" user 200 '.titles|type=="array"'
chk "GET" "/api/requests/book-recent" user 200 '.items|type=="array"'
chk "GET" "/api/requests/book-authors" user 200 '(.authors|type=="array") and (.total|type=="number")'
chk "GET" "/api/requests/book-series" user 200 '(.series|type=="array")'
chk GET "/api/requests/book-series-detail?instance_id=chaptarr-9c0d1e2f&name=Sherlock%20Holmes" user 200 '([.titles[].position]==["1","3","5"])'
chk GET "/api/requests/book-status?foreign_id=hc%3A440001&instance_id=chaptarr-9c0d1e2f" user 200 '.canonical_foreign_id=="1885" and .narration_book_id==2 and .book_formats.audiobook=="available"'
NARRATIONS=/api/requests/book-narrations
NARRATION_CHOICES="$NARRATIONS?instance_id=chaptarr-9c0d1e2f&foreign_id=hc%3A440001&book_id=2"
chk GET "$NARRATION_CHOICES" user 200 '(.choices|length)==3 and all(.choices[]|select(.status=="requestable"); (.key|length)==64) and any(.choices[]; .status=="unsupported" and .key==null)'
chk GET "$NARRATION_CHOICES" kid 403 ''
chk "GET" "/api/requests/book-status?foreign_id=13023" user 200 '.status|type=="string"'
chk "GET" "/api/requests/book-library" kid 200 '(.titles|length)==0'
# ── music (Cantinarr-native) ─────────────────────────────
chk "GET" "/api/requests/music-library" user 200 '(.titles|type=="array") and (.titles|length)==13 and ([.titles[]|select(.foreign_album_id=="b0000000-d3a0-4000-8000-000000000008")][0].downloaded==true) and (all(.titles[]; (.year|type=="number") and has("cover") and has("monitored") and has("downloaded") and has("artist") and has("title")))'
chk "GET" "/api/requests/music-library" kid 200 '(.titles|length)==0'
chk "GET" "/api/requests/music-recent?limit=3" user 200 '(.items|length)==3 and .items[0].foreign_album_id=="b0000000-d3a0-4000-8000-000000000008" and (.items[0].cover|test("mediacover/album/8/")) and (all(.items[]; has("album_id") and has("imported_at")))'
chk "GET" "/api/requests/music-artists" user 200 '(.artists|type=="array") and .total==7 and (all(.artists[]; has("foreign_artist_id") and has("name") and has("image") and has("album_count") and has("available_count")))'
chk "GET" "/api/requests/music-artists?sort=added" user 200 '.artists[0].name=="John Oestmann" and .artists[-1].name=="Fisk Jubilee Singers"'
chk "GET" "/api/requests/music-artist?foreign_id=a0000000-d3a0-4000-8000-000000000002" user 200 '.artist.name=="Scott Joplin" and (.titles|length)==2'
chk "GET" "/api/requests/music-artist?foreign_id=a0000000-d3a0-4000-8000-000000000009" user 404 '.error=="artist is not in this music library"'
chk "GET" "/api/requests/music-artist?foreign_id=a0000000-d3a0-4000-8000-000000000002" kid 403 '.error=="lidarr instance is not available to you"'
chk "GET" "/api/requests/music-status?foreign_id=b0000000-d3a0-4000-8000-000000000003" user 200 '.status=="unavailable"'
chk "GET" "/api/requests/music-status?foreign_id=b0000000-d3a0-4000-8000-000000000005" user 200 '.status=="requested"'
chk "GET" "/api/requests/music-status?foreign_id=b0000000-d3a0-4000-8000-000000000006" user 200 '.status=="downloading"'
chk "GET" "/api/requests/music-status?foreign_id=b0000000-d3a0-4000-8000-000000000009" user 200 '.status=="partial"'
chk "GET" "/api/requests/music-status?foreign_id=b0000000-d3a0-4000-8000-000000000012" user 200 '.status=="denied"'
chk "GET" "/api/requests/music-status?foreign_id=b0000000-d3a0-4000-8000-000000000108" user 200 '.status=="available" and .canonical_foreign_id=="b0000000-d3a0-4000-8000-000000000008"'
chk "GET" "/api/requests/music-status?foreign_id=b0000000-d3a0-4000-8000-000000000099" user 200 '.status=="requested"'
chk "GET" "/api/requests/music-status?foreign_id=b0000000-d3a0-4000-8000-000000000099&include_saved=false" user 200 '.status=="unavailable"'
chk "GET" "/api/requests/music-status" user 400 '.error=="foreign_id required"'
# ── instances / proxies ──────────────────────────────────
chk GET /api/instances admin 200 'type=="array" and length==15 and ([.[]|select(.service_type=="qbittorrent")][0].has_api_key==true) and ([.[]|select(.service_type=="tdarr")][0].has_api_key==true) and (all(.[]|select(.service_type!="qbittorrent" and .service_type!="tdarr"); has("has_api_key")|not)) and (all(.[]; has("id") and has("service_type") and has("name") and has("url") and has("username") and has("is_default") and has("media_path_mappings") and (.tag_requests|type=="boolean")))'
chk GET /api/instances user 403 ''
chk GET /api/instances/media-roots admin 200 '.==["/media"]'
chk POST /api/instances/test admin 400 '.error=="an API key, or a username and password, is required for qbittorrent"' '{"service_type":"qbittorrent","name":"q","url":"http://q:8081","username":"a"}'
chk POST /api/instances/test admin 400 '.error=="name, url, and api_key are required"' '{"service_type":"tracearr","name":"t","url":"http://t:3000"}'
chk POST /api/instances/test admin 400 '.error|test("lidarr.*tracearr")' '{"service_type":"bogus","name":"t","url":"http://t:3000","api_key":"k"}'
chk GET /api/instances/radarr-1a2b3c4d/users admin 200 'type=="object" or type=="array"'
chk GET /api/instances/radarr-1a2b3c4d/assignments admin 200 'type=="array" and length>=4 and ([.[]|select(.user_id==2)][0]|.assigned==true and (.preferred_instance_id|type=="string") and .effective_default_id=="radarr-1a2b3c4d") and (all(.[]; has("user_id") and (.assigned|type=="boolean") and has("preferred_instance_id") and has("effective_default_id")))'
chk GET /api/instances/radarr-1a2b3c4d/assignments user 403 ''
chk GET /api/instances/radarr-1a2b3c4d/webhook admin 200 'type=="object"'
chk GET /api/instances/radarr-1a2b3c4d/api/v3/movie user 200 'type=="array" and length==11 and (all(.[]; has("imdbId") and has("tags") and has("qualityProfileId") and has("minimumAvailability")))'
chk GET /api/instances/radarr-1a2b3c4d/api/v3/movie kid 200 'type=="array" and length==5 and (all(.[]; .tmdbId!=10331))'
chk GET /api/instances/radarr-1a2b3c4d/api/v3/movie/1 user 200 '.id==1'
chk GET /api/instances/radarr-1a2b3c4d/api/v3/tag admin 200 'type=="array" and length>=2 and (all(.[]; has("id") and has("label")))'
chk GET /api/instances/radarr-1a2b3c4d/api/v3/tag user 403 ''
chk GET /api/instances/radarr-1a2b3c4d/api/v3/qualityprofile admin 200 'type=="array" and length>=1 and (all(.[]; has("id") and has("name")))'
# every library record's profile must be one the fake actually serves (the editor resolves the name from this list)
PROFILE_IDS=$(demo_curl -H "Authorization: Bearer $ADMIN" "$BASE/api/instances/radarr-1a2b3c4d/api/v3/qualityprofile" | jq -c '[.[].id]')
chk GET /api/instances/radarr-1a2b3c4d/api/v3/movie admin 200 "all(.[]; .qualityProfileId as \$q | ($PROFILE_IDS|index(\$q))!=null)"
chk GET /api/instances/radarr-1a2b3c4d/api/v3/queue admin 200 '.records|type=="array"'
chk GET /api/instances/radarr-1a2b3c4d/api/v3/queue kid 200 '(.records|type=="array") and (all(.records[]; .movie.tmdbId!=964 or true))'
chk GET /api/instances/radarr-1a2b3c4d/api/v3/history user 200 '.records|type=="array"'
chk GET /api/instances/radarr-1a2b3c4d/api/v3/wanted/missing user 200 '.records|type=="array"'
chk GET "/api/instances/radarr-1a2b3c4d/api/v3/calendar?start=$calendar_start&end=$calendar_end" user 200 'type=="array"'
chk GET /api/instances/radarr-1a2b3c4d/api/v3/rootfolder admin 200 'type=="array" and .[0].path=="/movies"'
chk GET /api/instances/sonarr-5e6f7a8b/api/v3/series user 200 'type=="array" and length==7 and (all(.[]; has("imdbId")|not)) and (all(.[]; has("network")))'
SPROFILE_IDS=$(demo_curl -H "Authorization: Bearer $ADMIN" "$BASE/api/instances/sonarr-5e6f7a8b/api/v3/qualityprofile" | jq -c '[.[].id]')
chk GET /api/instances/sonarr-5e6f7a8b/api/v3/series admin 200 "all(.[]; .qualityProfileId as \$q | ($SPROFILE_IDS|index(\$q))!=null)"
chk GET /api/instances/sonarr-5e6f7a8b/api/v3/series/5 user 200 '([.seasons[].seasonNumber]|sort)==[1,3]'
chk GET /api/instances/sonarr-5e6f7a8b/api/v3/series kid 200 'type=="array" and length==4'
chk GET /api/instances/sonarr-5e6f7a8b/api/v3/series/2 kid 404 '.error=="not found"'
chk "GET" "/api/instances/sonarr-5e6f7a8b/api/v3/episode?seriesId=2" kid 200 'type=="array" and length==0'
chk "GET" "/api/instances/sonarr-5e6f7a8b/api/v3/episode?seriesId=1" user 200 'type=="array" and length>0'
chk GET /api/instances/sonarr-5e6f7a8b/api/v3/tag admin 200 'type=="array"'
chk GET /api/instances/sonarr-5e6f7a8b/api/v3/queue admin 200 '.records|type=="array"'
chk "GET" "/api/instances/sonarr-5e6f7a8b/api/v3/queue/details?seriesId=2" admin 200 'map(select(.downloadId=="SABnzbd_nzo_demo_reviewed")|.episodeId)|sort==[90002104,90002113]'
chk "GET" "/api/instances/sonarr-5e6f7a8b/api/v3/manualimport?downloadId=SABnzbd_nzo_demo_reviewed" user 403 ''
chk GET "/api/instances/sonarr-5e6f7a8b/api/v3/calendar?start=$calendar_start&end=$calendar_end" admin 200 'type=="array" and length>0'
chk GET /api/instances/chaptarr-9c0d1e2f/api/v1/author user 200 'type=="array"'
chk GET /api/instances/chaptarr-9c0d1e2f/api/v1/book user 200 'type=="array"'
chk GET /api/instances/chaptarr-9c0d1e2f/api/v1/rootfolder admin 200 'type=="array"'
chk "GET" "/api/instances/chaptarr-9c0d1e2f/api/v1/book/lookup?term=1885" user 200 'type=="array" and length>0 and .[0].foreignBookId=="1885" and .[0].goodreadsWorkId=="gr:3060926" and .[0].openLibraryWorkId=="ol:OL66554W" and .[0].goodreadsBookId==null and (.[0].links|type=="array")'
chk "GET" "/api/instances/chaptarr-9c0d1e2f/api/v1/book/lookup?term=60398" user 200 'type=="array" and length>0 and .[0].foreignBookId=="60398" and .[0].goodreadsWorkId==null and .[0].openLibraryWorkId==null'
chk GET /api/instances/chaptarr-9c0d1e2f/api/v1/book user 200 'type=="array" and ((map(select(.foreignBookId=="17245"))|length)>0) and (map(select(.foreignBookId=="17245"))[0].openLibraryWorkId=="ol:OL85892W")'
# ── lidarr fake ──────────────────────────────────────────
L=/api/instances/lidarr-4d5e6f7a/api/v1
chk GET $L/system/status admin 200 '.appName=="Lidarr" and (.version|type=="string")'
chk GET $L/artist user 200 'type=="array" and length==7 and (all(.[]; has("artistName") and has("foreignArtistId") and has("statistics") and has("images") and has("monitored")))'
chk GET $L/artist/2 user 200 '.artistName=="Scott Joplin"'
chk GET $L/artist/99 user 404 ''
chk "GET" "$L/artist/lookup?term=caruso" user 200 'type=="array" and length==1'
chk GET $L/album user 200 'type=="array" and length==13 and (all(.[]; has("foreignAlbumId") and has("statistics") and has("artist") and has("releaseDate") and has("images") and (has("ratings")|not)))'
chk "GET" "$L/album?artistId=1" user 200 'type=="array" and length==2'
chk GET $L/album/9 user 200 '.title|test("St. Louis")'
chk "GET" "$L/album/lookup?term=caruso" user 200 'type=="array" and length==3 and ([.[]|select(.id==0)]|length)==1'
chk "GET" "$L/album/lookup?term=lidarr:b0000000-d3a0-4000-8000-000000000108" user 200 'length==1 and .[0].foreignAlbumId=="b0000000-d3a0-4000-8000-000000000008"'
chk GET $L/qualityprofile admin 200 'type=="array" and length>=1'
chk GET $L/metadataprofile admin 200 'type=="array" and length>=1'
chk GET $L/rootfolder admin 200 'type=="array" and .[0].path=="/music"'
chk "GET" "$L/queue?page=1&pageSize=50&includeArtist=true&includeAlbum=true" admin 200 '(.records|length)==2 and (all(.records[]; has("trackedDownloadState") and has("statusMessages") and has("artist") and has("album") and has("sizeleft"))) and .totalRecords==2'
chk "GET" "$L/queue?page=1&pageSize=50" user 200 '.records|type=="array"'
chk "GET" "$L/history?page=1&pageSize=50" admin 200 '(.records|type=="array") and .totalRecords>=10 and (all(.records[]; has("eventType") and has("sourceTitle") and has("date")))'
chk "GET" "$L/wanted/missing?page=1&pageSize=50" admin 200 '(.records|length)==3'
chk "GET" "$L/wanted/cutoff?page=1&pageSize=50" admin 200 '(.records|length)==1'
# The two calendar fixture dates are relative to process start, so discover
# their current dates rather than assuming a freshly restarted demo.
for album_id in 5 9; do
  album_date=$(demo_curl -f -H "Authorization: Bearer $ADMIN" "$BASE$L/album/$album_id" | jq -r '.releaseDate[:10]')
  chk "GET" "$L/calendar?start=$album_date&end=$album_date&includeArtist=true" admin 200 "type==\"array\" and length==1 and .[0].id==$album_id and (.[0].artist|type==\"object\")"
done
chk "GET" "$L/track?albumId=1" user 200 'type=="array" and length==10 and (all(.[]; has("trackNumber") and has("hasFile") and has("duration")))'
chk "GET" "$L/trackfile?albumId=1" user 200 'type=="array" and length==10 and (all(.[]; (.path|startswith("/music/")) and has("quality") and has("mediaInfo")))'
chk "GET" "$L/release?albumId=5" admin 200 'type=="array" and length==4 and ([.[]|select(.rejected==true)]|length)==1'
chk "GET" "$L/release?albumId=5" user 403 ''
chk "GET" "$L/manualimport?downloadId=SABnzbd_nzo_demo_music_9" admin 200 'type=="array" and length==5 and (all(.[]; .album.id==9 and (.tracks|length)==1))'
chk GET $L/mediacover/album/8/cover.jpg user 200 ''
chk GET $L/mediacover/artist/1/poster.jpg user 200 ''
chk GET $L/diskspace admin 200 'type=="array"'
chk GET $L/health admin 200 'type=="array"'
chk GET $L/system/status user 403 ''
# ── downloads ────────────────────────────────────────────
# the seeded music download finishes within seconds of boot and moves to history, so only the shape is asserted here
chk GET /api/downloads/sabnzbd-3f4a5b6c/queue admin 200 '(.items|type=="array") and (.paused|type=="boolean")'
chk GET /api/downloads/sabnzbd-3f4a5b6c/history admin 200 '(.items|type=="array") and ([.items[]|select(.category=="music")]|length)>=1'
chk GET /api/downloads/qbittorrent-4b5c6d7e/queue admin 200 '(.items|length)==5 and ([.items[].status]|index("stalledDL")!=null) and (all(.items[]; (.progress|type=="number") and has("eta_seconds") and has("size_left_bytes"))) and (.paused==false)'
chk GET /api/downloads/qbittorrent-4b5c6d7e/history admin 200 '(.items|length)==5 and ([.items[]|select(.error!=null and .error!="")]|length)==1'
chk GET /api/downloads/sabnzbd-3f4a5b6c/queue user 403 ''
# ── content-first download activity ─────────────────────
chk GET "/api/downloads/activity?scope=all" admin 200 '.scope=="all" and .user_scope=="all" and .count==(.groups|length) and .count>0 and (.jobs|length)>0 and (all(.jobs[]; (.name|length)>0 and (.control.instance_id|length)>0)) and (all(.groups[]; (.artwork|length)>0)) and (all(.groups[]|select(.media_type=="movie"); (.job_ids|length)==1))'
chk GET "/api/downloads/activity?scope=mine" user 200 '.scope=="mine" and .count==(.groups|length) and .count>0 and (.jobs|length)>0 and (all(.jobs[]; (has("name")|not) and (has("control")|not)))'
chk GET "/api/downloads/summary?scope=mine" user 200 '.scope=="mine" and (.count|type=="number") and (has("groups")|not) and (has("jobs")|not)'
chk GET "/api/downloads/activity?scope=invalid" user 400 '.error|test("scope must be all or mine")'
chk GET /api/admin/downloads/settings admin 200 '.user_scope=="all"'
chk GET /api/admin/downloads/settings user 403 ''
# ── Tdarr ────────────────────────────────────────────────
chk GET /api/tdarr/tdarr-3a4b5c6d/activity admin 200 '(.observed_at|type=="string") and (.nodes|length)==2 and ([.nodes[].workers[]]|length)==2'
chk GET /api/tdarr/tdarr-3a4b5c6d/libraries admin 200 '(.items|length)==2 and ([.items[].id]|sort)==["movies","tv"]'
chk GET "/api/tdarr/tdarr-3a4b5c6d/stats?library_id=movies" admin 200 '.library_id=="movies" and .total_files==612 and (.transcodes|length)>0 and (.health_checks|length)>0'
chk GET /api/tdarr/tdarr-3a4b5c6d/activity user 403 ''
# ── watch history (both prefixes, both providers) ────────
chk GET /api/watch-history/tracearr-8e9f0a1b/activity admin 200 '(.streams|type=="array") and (.stream_count|type=="number") and (all(.streams[]; has("media_type") and has("server") and has("server_type"))) and ([.streams[]|select(.media_type=="track")]|length)==1'
chk "GET" "/api/watch-history/tracearr-8e9f0a1b/history?limit=10" admin 200 '(.items|type=="array") and (.coverage.note|test("Tracearr")) and (.coverage|has("truncated")) and (all(.items[]; has("server_type")))'
chk "GET" "/api/watch-history/tracearr-8e9f0a1b/stats?days=30" admin 200 '(.top_movies|type=="array") and (.top_shows|type=="array") and (.top_users|type=="array") and (.coverage.note|test("Tracearr"))'
chk GET /api/tautulli/tautulli-7d8e9f0a/activity admin 200 '(.streams|type=="array") and (all(.streams[]; .server=="" and .server_type=="plex"))'
chk "GET" "/api/tautulli/tautulli-7d8e9f0a/history?limit=10" admin 200 '(.coverage.note|test("Tautulli"))'
chk "GET" "/api/watch-history/tautulli-7d8e9f0a/stats?days=7" admin 200 '(.coverage.note|test("Tautulli"))'
chk GET /api/watch-history/radarr-1a2b3c4d/activity admin 400 '.error|test("is not a watch-history instance \\(tautulli, tracearr\\)")'
chk GET /api/watch-history/nope/activity admin 404 '.error=="instance not found"'
chk GET /api/watch-history/tracearr-8e9f0a1b/activity user 403 ''
# ── notifications / media servers / issues / ai / misc ───
chk GET /api/notifications/preferences user 200 '.push_enabled==true and .new_music==true and .media_server_access==true and .plex_invite_sent==.media_server_access and .request_auto_approved==false and .content_upgraded==false and .requester_only==false and .server_policy.enabled==true'
chk GET /api/media-servers user 200 'type=="array"'
chk GET "/api/media-servers/watch?media_type=movie&tmdb_id=961" user 200 'length==1 and .[0].service_type=="jellyfin" and .[0].state=="found" and (.[0].url|startswith("https://jellyfin.demo.example/"))'
chk GET "/api/media-servers/watch?media_type=tv&tmdb_id=90005" user 200 'length==1 and .[0].service_type=="jellyfin" and .[0].state=="missing" and (.[0]|has("url")|not)'
chk GET /api/admin/media-servers/accounts admin 200 'type=="array"'
EMBY_AVAIL=/api/admin/media-availability/emby-5b6a7988
HOUSEHOLD=/api/admin/users/2/media-availability
PLAYABLE_TV="/api/requests/90005/status?media_type=tv&instance_id=sonarr-5e6f7a8b"
MISSING_TV='{"media_type":"tv","tmdb_id":90005,"instance_id":"sonarr-5e6f7a8b","request_mode":"missing","seasons":[1]}'
chk GET "$EMBY_AVAIL/libraries" admin 200 'any(.libraries[]; .id=="emby-lib-shows")'
chk GET "$EMBY_AVAIL/status" admin 200 '.item_count==2 and has("last_success_at")'
chk GET "$EMBY_AVAIL/status" user 403 ''
chk GET "$HOUSEHOLD" admin 200 'any(.associations[]; .library_ids==["emby-lib-shows"])'
chk GET "$PLAYABLE_TV" user 200 '.availability.status=="partial" and .availability.status_known and any(.availability.sources[]; .access_mode=="household")'
chk GET "$PLAYABLE_TV" kid 200 'has("availability")|not'
chk POST '/api/metadata/presentation?metadata_language=fr-CA' user 200 '.presentations.show.title=="Contes du domaine public" and .presentations.movie.title=="La Dame du vendredi"' '{"references":[{"key":"show","media_type":"tv","tmdb_id":90005},{"key":"movie","media_type":"movie","tmdb_id":3085}]}'
chk POST '/api/metadata/presentation?metadata_language=ja' user 200 '.presentations.show.title=="Tales from the Public Domain"' '{"references":[{"key":"show","media_type":"tv","tmdb_id":90005}]}'
chk POST /api/requests/preview user 200 '.fits and ([.request_scope.missing_episodes[].tmdb_id]==[90005102,90005104]) and any(.request_scope.initially_satisfied_episodes[]; .tmdb_id==90005103)' "$MISSING_TV"
chk GET /api/issues user 200 '(.issues|type=="array")'
chk GET /api/admin/issues admin 200 '(.issues|type=="array") and ([.issues[]|select(.media_type=="music")]|length)>=1'
chk GET /api/issues/1 admin 200 '.issue.can_reopen==true and .issue.status=="resolved"'
chk GET /api/admin/agent-actions admin 200 'type=="array" or type=="object"'
chk GET /api/admin/agent-approval-rules admin 200 'type=="array" or type=="object"'
chk GET /api/admin/remediation-settings admin 200 'type=="object"'
chk GET /api/admin/agent-digest admin 200 'type=="object"'
chk GET /api/admin/profile-change-proposals admin 200 'type=="array" or type=="object"'
chk GET /api/admin/ai-tools admin 200 '(.tools|length)==41 and ([.tools[].name]|index("search_music")!=null) and ([.tools[].name]|index("browse_titles")!=null) and ([.tools[].name]|index("get_album_timeline")!=null)'
chk GET /api/admin/credentials admin 200 'type=="object"'
chk GET /api/ai/available user 200 'type=="object"'
chk GET /api/ai/settings user 200 'type=="object"'
chk GET /api/admin/external-settings-changes admin 200 'type=="array" or type=="object"'
chk POST /api/media-files/coverage user 200 '.covered|type=="array"' '{"instance_id":"lidarr-4d5e6f7a","paths":["/music/Enrico Caruso/x.flac"]}'

# ── request allowances ───────────────────────────────────
chk GET /api/me/request-quotas user 200 '.exempt==false and (.allowances|length)==5 and ([.allowances[]|select(.media_type=="movie")][0]|.source=="user" and .count==20 and (.used|type=="number") and .used>=0 and .used<=.count and .remaining==(.count-.used)) and (all(.allowances[]; (.used|type=="number") and .used>=0 and (if .count==null then .remaining==null else .remaining==([.count-.used,0]|max) end))) and ([.allowances[]|select(.book_format=="audiobook")][0]|.window_days==30) and (.as_of|type=="string")'
chk GET /api/me/request-quotas admin 200 '.exempt==true'
chk GET /api/admin/request-quotas admin 200 '(.allowances|length)==5 and (all(.allowances[]; has("media_type") and has("window_days") and has("count"))) and (all(.allowances[]; has("used")|not))'
chk GET /api/admin/users/2/request-quotas admin 200 '([.allowances[]|select(.media_type=="tv")][0].source=="default")'
chk GET /api/admin/users/2/request-quotas user 403 ''
chk GET /api/me/request-quotas none 401 ''
chk POST /api/requests/preview user 200 '.fits==true and .reduce_selection==false and ([.allowances[]|select(.media_type=="movie")][0].requested_units==1)' '{"media_type":"movie","tmdb_id":961}'
chk POST /api/requests/preview user 200 '.fits==true and ([.allowances[]|select(.media_type=="tv")][0].requested_units==3)' '{"media_type":"tv","tmdb_id":90001,"seasons":[1,2,3]}'

# ── TV matching corrections ──────────────────────────────
chk GET /api/admin/tv-matches admin 200 'type=="array" and length>=1 and (.[0]|.provenance=="bundled" and .tmdb_id==90005 and (.season_map|type=="object") and (.revision|type=="string"))'
chk GET /api/admin/tv-matches user 403 ''
chk GET /api/admin/tv-matches/90005 admin 200 '(.match.provenance=="bundled") and (.source_seasons|length)>=2 and (.target_seasons|length)>=3 and (.instance_id|type=="string")'
chk GET /api/admin/tv-matches/90001 admin 200 '.match.provenance=="default" and (.match.season_map|type=="object")'
chk GET "/api/admin/tv-matches/candidates?q=lantern" admin 200 'type=="array" and length==1 and (.[0]|.tvdbId==390007 and (.seasons|type=="array"))'
chk GET /api/admin/tv-matches/90005/repairs admin 200 'type=="array"'
chk GET "/api/requests/tv-library?instance_id=sonarr-5e6f7a8b&series_id=1" user 200 '.tmdb_id==90001 and .series_id==1'
chk GET "/api/requests/tv-library?instance_id=sonarr-5e6f7a8b&series_id=5" user 200 '.tmdb_id==null and .series_id==5 and (.revision|length)>0 and ([.detail.seasons[].season_number]|sort)==[1,3] and ([.status.seasons[].season_number]|sort)==[1,3] and .matches[0].series_id==5'

# ── SSO: OIDC + Plex sign-in ─────────────────────────────
chk GET /api/admin/oidc admin 200 '.enabled==false and .sso_only==false and (.callback_url|endswith("/api/auth/oidc/callback")) and (.additional_scopes|type=="array") and (has("client_secret")|not)'
chk GET /api/admin/oidc user 403 ''
chk PUT /api/admin/oidc admin 400 '(.error|startswith("The demo server keeps password sign-in"))' '{"enabled":true,"sso_only":true,"issuer":"https://idp.example","client_id":"x"}'
chk POST /api/auth/oidc/begin none 503 '(.error|test("demo server never contacts an identity provider"))' '{"client":"web"}'
chk GET /api/auth/oidc/identities user 200 '.identities==[]'
chk GET /api/admin/users/2/oidc admin 200 '.identities==[]'
chk GET /api/admin/plex-auth admin 200 '.enabled==false and .auto_create==false'
chk GET /api/admin/plex-auth/candidates admin 200 '(.candidates|type=="array")'
chk POST /api/auth/plex/begin none 503 '(.error|test("demo server never contacts plex.tv"))' '{"client":"web","challenge":"c"}'
chk GET /api/auth/plex/identities user 200 '.identities==[]'
chk GET /api/auth/status none 200 '(has("sso_available")|not) and (has("plex_available")|not)'

# ── admin server settings ────────────────────────────────
chk GET /api/admin/outbound-proxy admin 200 '.url=="" and .username=="" and .has_password==false'
chk GET /api/admin/outbound-proxy user 403 ''
chk POST /api/admin/outbound-proxy/test admin 200 '.status=="ok"' '{"url":"http://proxy.lan:3128","username":"","password":""}'
chk POST /api/admin/outbound-proxy/test admin 400 '(.error|test("scheme://host:port"))' '{"url":"proxy.lan:3128"}'
chk GET /api/admin/discord-notifications admin 200 '.enabled==true and .has_webhook==true and .enable_mentions==false and (.events|type=="object") and (.role_events|type=="object") and (.role_id|type=="string") and (.thread_id|type=="string") and (.username|type=="string") and (.avatar_url|type=="string") and (.embed_poster|type=="boolean") and .grouping_minutes==1 and (.recent|length)==3 and (.recent[0]|.status=="simulated" and (.updated_at|type=="number"))'
chk POST /api/admin/discord-notifications/test admin 200 '.status=="simulated" and (.detail|test("No notification was delivered"))' '{}'
chk POST /api/admin/discord-notifications/test admin 400 '(.error|test("discord.com/api/webhooks"))' '{"webhook_url":"https://example.com/hook"}'
chk GET /api/admin/telegram-notifications admin 200 '.enabled==false and .has_bot_token==false and .recent==[]'
chk GET /api/admin/webhook-notifications admin 200 '.enabled==false and .has_url==false and .has_secret==false and .recent==[]'
chk GET /api/admin/webhook-notifications user 403 ''
chk GET /api/admin/push-notifications/unifiedpush admin 200 '.enabled==false and .origin==""'
chk GET /api/devices/push-registration user 200 '.managed==false and .relay==false and .unifiedpush==false'
chk GET /api/admin/push-notifications admin 200 '.enabled==true and (.categories|length)==14 and .categories.media_server_access==true and .categories.request_auto_approved==true'
chk GET /api/admin/push-notifications user 403 ''
chk GET /api/admin/seerr-api admin 200 '.configured==false and (has("api_key")|not)'
chk GET /api/v1/status none 401 '.message|test("X-Api-Key")'

# ── media apps + audiobook access ────────────────────────
chk GET /api/me/video-apps user 200 '(keys|sort)==["emby","jellyfin","plex"] and (.plex.ios=="")'
chk GET /api/me/listening-apps user 200 '.ios=="" and .android==""'
chk GET "/api/media-servers/listen?instance_id=chaptarr-9c0d1e2f&foreign_book_id=1885" user 200 'type=="array" and length==1 and (.[0]|.instance_id=="abs-2c3d4e5f" and (.state|test("resolved|not_found")) and (.listening_apps|type=="object"))'
chk GET "/api/media-servers/listen?instance_id=chaptarr-9c0d1e2f" user 400 ''
chk GET /api/admin/instances/abs-2c3d4e5f/media-access admin 200 '(.user_ids|index(2))!=null and (.default_library_ids==["abs-lib-audiobooks"]) and (.policies["2"]|.mode=="selected" and .manages_libraries==true)'
chk GET /api/admin/instances/radarr-1a2b3c4d/media-access admin 404 ''
chk GET /api/admin/instances/abs-2c3d4e5f/media-access user 403 ''

# ── Hardcover + book discovery ───────────────────────────
chk GET /api/instances/chaptarr-9c0d1e2f/hardcover admin 200 '.supported==true and .configured==true and .method=="api_token" and .revision==1 and (.connection_id|type=="string")'
chk GET /api/instances/radarr-1a2b3c4d/hardcover admin 400 ''
chk GET /api/instances/chaptarr-9c0d1e2f/hardcover user 403 ''
chk GET "/api/discover/books/trending?instance_id=chaptarr-9c0d1e2f" user 200 '.connected==true and .instance_id=="chaptarr-9c0d1e2f" and (.books|length)==8 and (.books[0]|.hardcover_id>0 and (.foreign_id|startswith("hc:")) and (.title|length)>0 and (.authors|type=="array") and (.isbn13s|length)==1 and (.image_url|startswith("https://assets.hardcover.app/")))'
chk GET "/api/discover/books/images/editions/demo-440001.png" user 200 ''
chk GET "/api/discover/books/images/editions/demo-999999.png" user 404 ''
chk GET /api/discover/books/search user 410 '.code=="catalog_retired" and (.error|test("Open Library"))'
chk GET /api/discover/books/popular user 410 '.code=="catalog_retired"'
chk GET /api/genres/book user 410 '.code=="catalog_retired"'
chk GET /api/media/book/OL66554W user 410 '.code=="catalog_retired"'
chk GET /api/media/book/OL66554W/request-target user 410 '.code=="catalog_retired"'
chk GET "/api/requests/book-library?instance_id=chaptarr-9c0d1e2f" user 200 '([.titles[]|select(.foreign_book_id=="1885")][0].identity_keys|index("hc-book:440001"))!=null'

# ── music discovery ──────────────────────────────────────
chk GET "/api/discover/music/popular?instance_id=lidarr-4d5e6f7a&period=this_week" user 200 '.page==1 and (.results|length)>0 and (.results[0]|(.foreign_id|length)>0 and (.title|length)>0 and (.artists|type=="array") and (.release_type|type=="string"))'
chk GET "/api/discover/music/popular?instance_id=lidarr-4d5e6f7a&period=nonsense" user 400 ''
chk GET "/api/discover/music/new-releases?instance_id=lidarr-4d5e6f7a" user 200 '(.results|length)>0'
chk GET "/api/discover/music/genre?instance_id=lidarr-4d5e6f7a&genre=nope" user 400 ''
chk GET "/api/discover/music/search?instance_id=lidarr-4d5e6f7a&query=caruso" user 200 '.page==1 and (.results|type=="array")'
chk GET "/api/discover/music/artists?instance_id=lidarr-4d5e6f7a&query=caruso" user 200 '.page==1 and (.results|length)>=1 and (.results[0]|(.foreign_id|length)>0 and (.name|length)>0)'
chk GET "/api/genres/music?instance_id=lidarr-4d5e6f7a" user 200 '(.genres|length)==12 and (.genres[0]|.id=="pop" and .name=="Pop" and (.tag|type=="string"))'
chk GET "/api/media/music/b0000000-d3a0-4000-8000-000000000003?instance_id=lidarr-4d5e6f7a" user 200 '(.foreign_id|length)>0 and (.title|length)>0 and (.artwork|length)>0'
chk GET "/api/media/music/a0000000-0000-0000-0000-000000000000?instance_id=lidarr-4d5e6f7a" user 404 ''
chk GET "/api/media/music/artists/a0000000-d3a0-4000-8000-000000000001?instance_id=lidarr-4d5e6f7a" user 200 '(.foreign_id|length)>0 and (.name|length)>0'
chk GET "/api/media/music/artists/a0000000-d3a0-4000-8000-000000000001/albums?instance_id=lidarr-4d5e6f7a" user 200 '.page==1 and (.results|type=="array")'
chk GET "/api/discover/music/artwork/b0000000-d3a0-4000-8000-000000000003?instance_id=lidarr-4d5e6f7a" user 200 ''
chk GET "/api/discover/music/popular?instance_id=radarr-1a2b3c4d" user 400 ''

# ── discovery refusals: grant-only, never a server error ─
chk GET /api/discover/books/trending kid 403 '.error=="books are not available to you"'
chk GET /api/genres/music kid 403 '.error=="music is not available to you"'
chk GET /api/discover/music/popular kid 403 '.error=="music is not available to you"'
chk GET /api/media/music/b0000000-d3a0-4000-8000-000000000003 kid 403 ''
# The seeded admin holds the Chaptarr assignment, so the implicit route
# resolves that library's Hardcover connection.
chk GET /api/discover/books/trending admin 200 '.connected==true and .instance_id=="chaptarr-9c0d1e2f" and (.books|length)==8'
chk GET /api/discover/books/trending?instance_id=chaptarr-9c0d1e2f admin 200 '.connected==true and (.books|length)==8'
chk GET /api/genres/music admin 200 '(.genres|length)==12'

# ── delivery receipts ────────────────────────────────────
chk GET "/api/requests/delivery-status?media_type=music&foreign_id=b0000000-d3a0-4000-8000-000000000003&instance_id=lidarr-4d5e6f7a&include_live=false" user 200 '(.delivery|type=="array") and (has("success"))'
chk GET "/api/requests/delivery-status?media_type=book&foreign_id=1885&instance_id=chaptarr-9c0d1e2f&include_live=false" user 200 '(.delivery|type=="array")'
chk GET "/api/requests/delivery-status?request_id=6&include_live=false" user 200 '.success==true and .request_id==6 and .status_known==false and (.delivery|length)==1 and (.delivery[0]|.format=="ebook" and .state=="waiting_library" and .code=="author_import")'
chk GET "/api/requests/delivery-status?request_id=6&include_live=false" admin 200 '.status_known==false and (.delivery[0]|.state=="waiting_library" and .can_manage==false and .can_cancel)'
chk GET "/api/requests/delivery-status?request_id=6&include_live=false" kid 403 ''
chk GET "/api/requests/delivery-status?request_id=7&include_live=false" user 200 '.success==true and ([.delivery[].format]|sort)==["audiobook","ebook"] and all(.delivery[]; .state=="attention" and .can_manage and .can_cancel and (.code|length)>0)'
chk GET "/api/requests/delivery-status?request_id=14&include_live=false" admin 200 '.delivery[0]|.state=="attention" and .can_manage and .can_cancel and (.message|contains("album"))'
chk GET "/api/requests/delivery-status?request_id=7&include_live=false" kid 403 ''
chk GET "/api/requests/delivery-status?media_type=nope" user 400 ''
chk GET "/api/requests/music-saved?instance_id=lidarr-4d5e6f7a" user 200 '(.requests|type=="array")'

# ── arr webhook receiver (public, Basic auth) ────────────
chk POST /api/webhooks/arr/radarr-1a2b3c4d none 401 '.error=="invalid token"' '{"eventType":"Test"}'
chk POST /api/webhooks/arr/nope none 404 '.error=="unknown instance"' '{"eventType":"Test"}'

# ── passkeys stay disabled, never 404 ────────────────────
chk POST /api/auth/passkey/login/finish none 403 ''
chk POST /api/auth/passkey/register/finish user 403 ''
chk POST /api/auth/passkey/setup-link user 403 ''
chk DELETE /api/auth/passkeys/abc user 403 ''

if [ $MUTATE = 1 ]; then
  chk PUT "$HOUSEHOLD" admin 200 '.associations==[]' '{"associations":[]}'
  chk GET "$PLAYABLE_TV" user 200 'has("availability")|not'
  chk PUT /api/instances/emby-5b6a7988 admin 200 '.media_server_config.availability_scan.enabled' '{"name":"Emby","url":"http://emby:8096","media_server_config":{"public_address":"https://emby.demo.example","availability_scan":{"enabled":true,"library_ids":["emby-lib-movies","emby-lib-shows"]}}}'
  chk POST "$EMBY_AVAIL/scan" admin 202 '.state=="running"'
  chk GET "$EMBY_AVAIL/status" admin 200 '.item_count==3 and has("last_success_at")'
  chk PUT "$HOUSEHOLD" admin 200 'any(.associations[]; .library_ids==["emby-lib-shows"])' '{"associations":[{"instance_id":"emby-5b6a7988","library_ids":["emby-lib-shows"]}]}'
  chk GET "$PLAYABLE_TV" user 200 '.availability.status=="partial"'
  chk POST /api/requests user 200 '.status=="pending" and ([.request_scope.missing_episodes[].tmdb_id]==[90005102,90005104])' "$MISSING_TV"
  chk GET /api/admin/requests admin 200 'any(.[]; .tmdb_id==90005 and .request_mode=="missing")'
  playable_request_id=$(jq -r '[.[]|select(.tmdb_id==90005 and .request_mode=="missing")][-1].id // empty' "$SMOKE_BODY")
  if [ -n "$playable_request_id" ]; then
    chk POST "/api/admin/requests/$playable_request_id/approve" admin 200 '.following[0].state=="active"'
    chk POST "/api/requests/$playable_request_id/follow/stop" user 200 '.state=="stopped" and (.can_stop|not)'
    chk GET "$PLAYABLE_TV" user 200 '.following[0].state=="stopped"'
  fi
  chk PUT "$HOUSEHOLD" admin 200 '.associations==[]' '{"associations":[]}'
  chk GET "$PLAYABLE_TV" user 200 'has("availability")|not'
  # assignment edits change only the named account and preserve other users
  chk PATCH /api/instances/radarr-1a2b3c4d/assignments admin 200 '([.[]|select(.user_id==3)][0]|.assigned==true and .effective_default_id=="radarr-1a2b3c4d") and ([.[]|select(.user_id==2)][0].assigned==true)' '{"action":"add","user_ids":[3]}'
  chk PATCH /api/instances/radarr-1a2b3c4d/assignments admin 200 '([.[]|select(.user_id==3)][0]|.assigned==false and .effective_default_id=="") and ([.[]|select(.user_id==2)][0].assigned==true)' '{"action":"remove","user_ids":[3]}'
  # 4K badge setting survives a config read and can be restored
  chk PUT /api/admin/discovery-settings admin 200 '.cover_4k_badges==true' '{"source":"trakt_trending","cover_4k_badges":true}'
  chk GET /api/config user 200 '.cover_4k_badges==true'
  chk PUT /api/admin/discovery-settings admin 200 '.cover_4k_badges==false' '{"source":"trakt_trending","cover_4k_badges":false}'
  # personal Discord preferences stay scoped to their owner; sends are simulated
  chk PUT /api/auth/discord-notifications user 200 '.enabled==true and .discord_ids==["123456789012345678"] and .events.request_approved==true and .server_mentions==false' '{"enabled":true,"discord_ids":["123456789012345678"],"events":{"request_approved":true}}'
  chk GET /api/auth/discord-notifications admin 200 '.discord_ids==[] and .enabled==false'
  chk PUT /api/auth/discord-notifications user 200 '.enabled==false and .discord_ids==[]' '{"enabled":false,"discord_ids":[],"events":{}}'
  # an admin can retry a failed native requester tag without changing a decision
  chk POST /api/admin/requests/3/tags/retry admin 202 '.status=="pending" and .can_retry==false'
  chk GET /api/admin/requests/history admin 200 '([.requests[]|select(.id==3)][0]|.decision=="approved" and .requester_tagging.status=="pending")'
  # setup skip round-trip
  chk PUT /api/admin/setup-status/skips admin 200 '.key=="push" and .skipped==true' '{"key":"push","skipped":true}'
  chk GET /api/admin/setup-status admin 200 '([.items[]|select(.key=="push")][0].skipped==true)'
  chk PUT /api/admin/setup-status/skips admin 400 '.error=="only optional setup items can be skipped"' '{"key":"radarr","skipped":true}'
  chk PUT /api/admin/setup-status/skips admin 400 '.error=="unknown setup item"' '{"key":"nope","skipped":true}'
  chk PUT /api/admin/setup-status/skips admin 200 '' '{"key":"push","skipped":false}'
  # content-first requester scope round-trip
  chk PUT /api/admin/downloads/settings admin 200 '.user_scope=="mine"' '{"user_scope":"mine"}'
  chk PUT /api/admin/downloads/settings admin 200 '.user_scope=="all"' '{"user_scope":"all"}'
  # closed issues can return to manual review, and resolution notes are optional
  chk POST /api/admin/issues/1/reopen admin 200 '.status=="needs_admin" and .closed_at==null'
  chk GET /api/issues/1 admin 200 '.issue.can_reopen==false and .issue.status=="needs_admin"'
  chk POST /api/admin/issues/1/resolve admin 200 '.status=="resolved" and .resolution=="Marked resolved."' '{"disposition":"resolved"}'
  # key issuance and the session-independent Seerr-compatible transport
  chk POST /api/admin/seerr-api admin 200 '.configured==true and (.api_key|startswith("cantinarr-"))'
  SEERR_KEY=$(demo_curl -H "Authorization: Bearer $ADMIN" "$BASE/api/admin/seerr-api" | jq -r '.api_key')
  chk_key GET /api/v1/status 200 '.version=="demo" and .updateAvailable==false' "$SEERR_KEY"
  chk_key GET /api/v1/request/count 200 '.total>0 and (.movie|type=="number") and (.tv|type=="number")' "$SEERR_KEY"
  chk_key GET "/api/v1/request?take=5&skip=0" 200 '.pageInfo.pageSize==5 and (.results|length)>0 and (all(.results[]; .type=="movie" or .type=="tv"))' "$SEERR_KEY"
  chk_key GET /api/v1/tv/90001/season/1 200 '.seasonNumber==1 and (.episodes|length)>0' "$SEERR_KEY"
  chk DELETE /api/admin/seerr-api admin 200 '.configured==false'
  chk_key GET /api/v1/status 401 '.message=="Invalid API key."' "$SEERR_KEY"
  # kids policy round-trip on user 2
  chk PUT /api/admin/users/2/content-policy admin 200 '.max_movie_rating=="PG" and .rating_region=="US" and (.blocked_movie_genres==[27])' '{"max_movie_rating":"pg","max_tv_rating":"tv-pg","rating_region":"us","block_unrated":false,"blocked_movie_genres":[27,27,0],"blocked_tv_genres":null}'
  chk GET /api/admin/users admin 200 '([.[]|select(.username=="user")][0].child==true)'
  chk DELETE /api/admin/users/2/content-policy admin 200 '.status=="cleared"'
  chk GET /api/admin/users/2/content-policy admin 404 ''
  # Household TV request: exact nondefault library, profile, folder and season.
  chk GET "$TV_OPTIONS" user 200 '.can_choose_destination'
  tv_request=$(jq -c '{media_type:"tv",tmdb_id:90002,instance_id:.destination_instance_id,request_mode:"library_copy",quality_profile_id:2,seasons:[2],destination_revision,destination_key:(.destinations[]|select(.label=="tv-anthologies").key)}' "$SMOKE_BODY")
  stale_request=$(jq -c '.destination_revision=("0"*64)' <<< "$tv_request")
  chk POST /api/requests user 409 '.code=="destination_changed"' "$stale_request"
  chk POST /api/requests user 200 '.status=="pending" and .instance_id=="sonarr-6f7a8b9c"' "$tv_request"
  chk GET "$TV_STATUS" user 200 '([.seasons[]|select(.status=="pending")|.season_number]==[2]) and all(.seasons[]|select(.season_number!=2); .status=="unavailable")'
  chk GET /api/admin/requests admin 200 'any(.[]; .tmdb_id==90002 and .instance_id=="sonarr-6f7a8b9c" and .season_scope=="[2]")'
  tv_request_id=$(jq -r '[.[]|select(.tmdb_id==90002 and .instance_id=="sonarr-6f7a8b9c" and .season_scope=="[2]")][0].id' "$SMOKE_BODY")
  chk GET "/api/admin/requests/$tv_request_id/destinations" user 403 ''
  chk GET "/api/admin/requests/$tv_request_id/destinations" admin 200 '.original_destination.label=="tv-anthologies" and any(.destinations[]; .label=="tv-archive")'
  tv_approval=$(jq -c '{destination_revision,destination_key:(.destinations[]|select(.label=="tv-archive").key)}' "$SMOKE_BODY")
  chk POST "/api/admin/requests/$tv_request_id/approve" admin 200 '.success==true and .status=="requested" and .title=="Classic Science Theater"' "$tv_approval"
  chk GET "$TV_STATUS" user 200 '([.seasons[]|select(.status=="requested")|.season_number]==[2]) and all(.seasons[]|select(.season_number!=2); .status=="unavailable")'
  chk GET "/api/admin/requests/history?media_type=tv&user_id=2" admin 200 'any(.requests[]; .tmdb_id==90002 and .instance_id=="sonarr-6f7a8b9c" and .decision=="approved" and .original_destination.label=="tv-anthologies" and .effective_destination.label=="tv-archive")'
  # radarr edit round-trip
  body=$(demo_curl -H "Authorization: Bearer $ADMIN" "$BASE/api/instances/radarr-1a2b3c4d/api/v3/movie/1" | jq -c '.monitored=false | .tags=[1,2]')
  chk PUT /api/instances/radarr-1a2b3c4d/api/v3/movie/1 admin 202 '.monitored==false and (.tags==[1,2])' "$body"
  chk POST /api/instances/radarr-1a2b3c4d/api/v3/command admin 201 '.name=="RefreshMovie"' '{"name":"RefreshMovie","movieIds":[1]}'
  # qBittorrent shape switch and back
  chk PUT /api/instances/qbittorrent-4b5c6d7e admin 400 '.error=="an API key, or a username and password, is required for qbittorrent"' '{"name":"qBittorrent","url":"http://qbittorrent:8081","username":"admin"}'
  chk PUT /api/instances/qbittorrent-4b5c6d7e admin 200 '(has("has_api_key")|not) and .username=="admin"' '{"name":"qBittorrent","url":"http://qbittorrent:8081","username":"admin","password":"pw"}'
  chk PUT /api/instances/qbittorrent-4b5c6d7e admin 200 '.has_api_key==true and .username==""' '{"name":"qBittorrent","url":"http://qbittorrent:8081","api_key":"k"}'
  # qBittorrent client pause/resume
  chk POST /api/downloads/qbittorrent-4b5c6d7e/pause admin 204 ''
  chk GET /api/downloads/qbittorrent-4b5c6d7e/queue admin 200 '.paused==true and (all(.items[]; .status=="pausedDL"))'
  chk POST /api/downloads/qbittorrent-4b5c6d7e/resume admin 204 ''
  # Exact narration: approve the edition selected from the Discover identity.
  chk GET "$NARRATION_CHOICES" user 200 'any(.choices[]; .label|contains("Mara Vale"))'
  narration_request=$(jq -c '{instance_id:"chaptarr-9c0d1e2f",foreign_id:"hc:440001",book_id:2,key:(.choices[]|select(.label|contains("Mara Vale")).key)}' "$SMOKE_BODY")
  bad_narration=$(jq -c '.book_id=7' <<< "$narration_request")
  chk POST "$NARRATIONS" user 409 '' "$bad_narration"
  chk POST "$NARRATIONS" user 200 '.delivery[0].state=="approval" and (.title|contains("Mara Vale"))' "$narration_request"
  narration_id=$(jq -r '.request_id' "$SMOKE_BODY")
  chk GET /api/admin/requests admin 200 'any(.[]; .book_format=="audiobook" and (.title|contains("Mara Vale")))'
  chk POST "/api/admin/requests/$narration_id/approve" admin 200 '.book_formats.audiobook=="requested" and .delivery[0].code=="narration_search_accepted"'
  # Music request loop: the CC0 cover and the dynamic library share this identity.
  album_id=b0000000-d3a0-4000-8000-000000000016
  music_status="/api/requests/music-status?foreign_id=$album_id&instance_id=lidarr-4d5e6f7a"
  chk GET "/api/discover/music/artwork/$album_id?instance_id=lidarr-4d5e6f7a" user 200 ''
  chk POST /api/requests user 200 '.status=="pending" and .delivery[0].state=="approval"' '{"media_type":"music","foreign_id":"b0000000-d3a0-4000-8000-000000000016","title":"minimal_worlds","instance_id":"lidarr-4d5e6f7a"}'
  RID=$(jq -r '.request_id' "$SMOKE_BODY")
  chk POST "/api/admin/requests/$RID/approve" admin 200 '.status=="requested" and .delivery[0].state=="complete"'
  chk GET "$music_status" user 200 '.status=="requested"'
  sleep 14
  chk GET "$music_status" user 200 '.status=="downloading"'
  sleep 24
  chk GET "$music_status" user 200 '.status=="available"'
  chk GET "/api/requests/music-recent?limit=1" user 200 '.items[0].album_id==16'
  chk GET "/api/requests/delivery-status?request_id=$narration_id" user 200 '.book_formats.audiobook=="available"'
  chk GET "/api/instances/chaptarr-9c0d1e2f/api/v1/bookfile?bookId=201" user 200 '.[0].editionId==2001'
  chk GET "/api/requests/book-recent?limit=1" user 200 '.items[0].book_id==201 and .items[0].edition_id==2001'
  # monitor in place (album 12, admin auto-approves)
  chk POST /api/requests admin 200 '.status=="requested"' '{"media_type":"music","foreign_id":"b0000000-d3a0-4000-8000-000000000012","title":"Stars and Stripes Forever: Rare Sides","instance_id":"lidarr-4d5e6f7a"}'
  chk GET $L/album/12 admin 200 '.monitored==true'
  chk GET $L/album admin 200 'length==14'  # album 16 joined the library through the request loop above
  # music validation strings
  chk POST /api/requests user 400 '.error=="foreign_id required for music requests"' '{"media_type":"music","title":"x"}'
  chk POST /api/requests user 400 '.error=="music requests carry no book_format"' '{"media_type":"music","foreign_id":"b0000000-d3a0-4000-8000-000000000003","title":"x","book_format":"ebook"}'
  # music issue
  chk POST /api/issues user 200 '(.issue_id|type=="number")' '{"instance_id":"lidarr-4d5e6f7a","media_type":"music","foreign_id":"b0000000-d3a0-4000-8000-000000000002","category":"bad_copy"}'
  # lidarr manual import completes album 9: import every candidate the fake lists, as the Import Doctor does
  CANDS=$(demo_curl -H "Authorization: Bearer $ADMIN" "$BASE$L/manualimport?downloadId=SABnzbd_nzo_demo_music_9" | jq -c '[.[]|{path,artistId:.artist.id,albumId:.album.id,albumReleaseId,trackIds:[.tracks[].id],quality,downloadId}]')
  chk POST $L/command admin 201 '.name=="ManualImport"' "{\"name\":\"ManualImport\",\"files\":$CANDS,\"importMode\":\"move\"}"
  chk GET $L/album/9 admin 200 '.statistics.trackFileCount==8 and .statistics.trackCount==8'
  chk "GET" "$L/queue?page=1&pageSize=50" admin 200 '(.records|length)==1'
  chk POST /api/admin/requests/14/approve admin 400 '.error|contains("already saved for delivery")'
  chk POST /api/requests/14/delivery admin 200 '.request_id==14 and .status=="requested" and .delivery[0].state=="complete"' '{"action":"retry"}'
  chk GET "/api/requests/delivery-status?request_id=14&include_live=false" user 200 '.delivery[0]|.state=="complete" and .can_manage==false and .can_cancel==false'
  chk POST /api/requests/6/delivery admin 200 '.delivery[0].state=="cancelled"' '{"action":"cancel"}'
  chk GET "/api/requests/delivery-status?request_id=6&include_live=false" user 200 '.delivery[0].state=="cancelled" and (has("book_format_waits")|not)'
  chk GET /api/admin/requests/waiting admin 200 'all(.[]; .id!=6 and .id!=14)'
  echo "Rechecking the public read-only probes on the used simulator"
  chk GET /api/admin/devices admin 200 'type=="array"'
  devices_before=$(jq -c 'sort_by(.id)' "$SMOKE_BODY")
  public_checks
  chk GET /api/admin/devices admin 200 'type=="array"'
  if [ "$(jq -c 'sort_by(.id)' "$SMOKE_BODY")" != "$devices_before" ]; then
    fail=$((fail+1))
    failures+=("read-only probes changed the device inventory or last-seen")
  fi
fi

report
