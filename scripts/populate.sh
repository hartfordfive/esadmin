#!/usr/bin/env bash
# Fill a dummy Elasticsearch index with realistic-looking "orders" so there is
# something to look at in esadmin (Indices, Mappings, Search, Shards...).
#
# Needs only bash (3.2+, so the stock macOS one works) and curl.
#
#   scripts/populate.sh                                # 1000 docs into esadmin-test on localhost:9200
#   scripts/populate.sh -n 50000 -i orders-demo        # more docs, another index
#   scripts/populate.sh -u https://es1:9200 -a elastic:changeme -k
#   ES_API_KEY=... scripts/populate.sh -u https://es1:9200
#   scripts/populate.sh --recreate                     # delete the index first, then load
#
# The index gets an explicit mapping with keyword, text (+keyword), date,
# integer, double, scaled_float, boolean, ip, geo_point, an object and a
# nested field, so the Mappings page has something to show.
set -euo pipefail

ES_URL="${ES_URL:-https://localhost:9200}"
INDEX="esadmin-test"
COUNT=1000
BATCH=500
SHARDS=3
REPLICAS=1
AUTH="${ES_AUTH:-}"
API_KEY="${ES_API_KEY:-}"
INSECURE=""
RECREATE=0

usage() {
  cat <<EOF
Usage: $0 [options]

  -u URL        Elasticsearch URL (default: \$ES_URL or http://localhost:9200)
  -i NAME       index name (default: esadmin-test)
  -n COUNT      number of documents (default: 1000)
  -b SIZE       documents per _bulk request (default: 500)
  -s N          primary shards when the index is created (default: 3)
  -r N          replicas when the index is created (default: 1)
  -a USER:PASS  basic auth (or set ES_AUTH)
  -K KEY        API key, base64 "id:key" form (or set ES_API_KEY)
  -k            don't verify the TLS certificate (labs only)
  --recreate    delete the index first if it exists
  -h            this help
EOF
}

while [ $# -gt 0 ]; do
  case "$1" in
    -u) ES_URL="$2"; shift 2 ;;
    -i) INDEX="$2"; shift 2 ;;
    -n) COUNT="$2"; shift 2 ;;
    -b) BATCH="$2"; shift 2 ;;
    -s) SHARDS="$2"; shift 2 ;;
    -r) REPLICAS="$2"; shift 2 ;;
    -a) AUTH="$2"; shift 2 ;;
    -K) API_KEY="$2"; shift 2 ;;
    -k) INSECURE="-k"; shift ;;
    --recreate) RECREATE=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown option: $1" >&2; usage >&2; exit 2 ;;
  esac
done

case "$COUNT$BATCH$SHARDS$REPLICAS" in
  *[!0-9]*) echo "-n, -b, -s and -r take whole numbers" >&2; exit 2 ;;
esac
ES_URL="${ES_URL%/}"

# es METHOD PATH [BODY_FILE] -> prints the response body, returns non-zero on HTTP >= 400.
es() {
  local method="$1" path="$2" body="${3:-}" out code ctype="application/json"
  case "$path" in *_bulk*) ctype="application/x-ndjson" ;; esac
  local args=(-sS -w '\n%{http_code}' -H "Content-Type: $ctype")
  [ -n "$INSECURE" ] && args+=(-k)
  # curl -X HEAD would wait for a body that never comes; -I is the real HEAD.
  if [ "$method" = HEAD ]; then args+=(-I); else args+=(-X "$method"); fi
  [ -n "$AUTH" ] && args+=(-u "$AUTH")
  [ -n "$API_KEY" ] && args+=(-H "Authorization: ApiKey $API_KEY")
  [ -n "$body" ] && args+=(--data-binary "@$body")
  out="$(curl "${args[@]}" "$ES_URL/$path")" || return 1
  code="${out##*$'\n'}"
  printf '%s' "${out%$'\n'*}"
  [ "$code" -lt 400 ]
}

TMP="$(mktemp -d 2>/dev/null || mktemp -d -t esadmin-populate)"
trap 'rm -rf "$TMP"' EXIT

echo "Elasticsearch: $ES_URL"
if ! es GET "" >/dev/null; then
  echo "Cannot reach $ES_URL (check -u, -a/-K and -k)" >&2
  exit 1
fi

if es HEAD "$INDEX" >/dev/null 2>&1; then
  if [ "$RECREATE" = 1 ]; then
    echo "Deleting existing index $INDEX"
    es DELETE "$INDEX" >/dev/null
  else
    echo "Index $INDEX already exists: adding documents to it (use --recreate to start over)"
  fi
fi

if ! es HEAD "$INDEX" >/dev/null 2>&1; then
  echo "Creating index $INDEX ($SHARDS shards, $REPLICAS replicas)"
  cat >"$TMP/mapping.json" <<EOF
{
  "settings": { "number_of_shards": $SHARDS, "number_of_replicas": $REPLICAS },
  "mappings": {
    "properties": {
      "@timestamp":     { "type": "date" },
      "order_id":       { "type": "keyword" },
      "status":         { "type": "keyword" },
      "channel":        { "type": "keyword" },
      "payment_method": { "type": "keyword" },
      "currency":       { "type": "keyword" },
      "total":          { "type": "double" },
      "discount_pct":   { "type": "scaled_float", "scaling_factor": 100 },
      "item_count":     { "type": "integer" },
      "is_gift":        { "type": "boolean" },
      "client_ip":      { "type": "ip" },
      "tags":           { "type": "keyword" },
      "notes":          { "type": "text" },
      "customer": {
        "properties": {
          "id":       { "type": "keyword" },
          "name":     { "type": "text", "fields": { "keyword": { "type": "keyword", "ignore_above": 256 } } },
          "email":    { "type": "keyword" },
          "country":  { "type": "keyword" },
          "city":     { "type": "keyword" },
          "location": { "type": "geo_point" }
        }
      },
      "items": {
        "type": "nested",
        "properties": {
          "sku":      { "type": "keyword" },
          "name":     { "type": "text" },
          "category": { "type": "keyword" },
          "qty":      { "type": "integer" },
          "price":    { "type": "double" }
        }
      }
    }
  }
}
EOF
  if ! resp="$(es PUT "$INDEX" "$TMP/mapping.json")"; then
    echo "Index creation failed: $resp" >&2
    exit 1
  fi
fi

# ---- data pools (city|country|lat|lon) ----
CITIES=("Montreal|CA|45.5017|-73.5673" "Toronto|CA|43.6532|-79.3832" "Vancouver|CA|49.2827|-123.1207" "New York|US|40.7128|-74.0060"
  "Chicago|US|41.8781|-87.6298" "Austin|US|30.2672|-97.7431" "Paris|FR|48.8566|2.3522" "Lyon|FR|45.7640|4.8357" "Berlin|DE|52.5200|13.4050"
  "London|GB|51.5072|-0.1276" "Madrid|ES|40.4168|-3.7038" "Tokyo|JP|35.6762|139.6503" "Sydney|AU|-33.8688|151.2093" "Sao Paulo|BR|-23.5505|-46.6333")
FIRST=(Alex Sam Jordan Taylor Morgan Casey Jamie Robin Avery Charlie Dana Elliot Frankie Harper Jesse Kai Lee Noa Quinn Riley)
LAST=(Martin Tremblay Roy Smith Garcia Muller Rossi Silva Kim Nguyen Dubois Cohen Lopez Brown Wilson Leblanc Gagnon Park Ito Novak)
# Lower-case copies for e-mail addresses (bash 3.2 has no ${x,,}, and tr per doc is slow).
FIRST_LC=(); for x in "${FIRST[@]}"; do FIRST_LC+=("$(printf '%s' "$x" | tr 'A-Z' 'a-z')"); done
LAST_LC=(); for x in "${LAST[@]}"; do LAST_LC+=("$(printf '%s' "$x" | tr 'A-Z' 'a-z')"); done
PRODUCTS=("KB-100|Mechanical keyboard|electronics|89.99" "MS-220|Wireless mouse|electronics|29.50" "HD-310|Noise cancelling headphones|electronics|199.00"
  "MN-27Q|27 inch monitor|electronics|329.99" "BK-ES8|Elasticsearch in Action (book)|books|54.95" "BK-GO2|Learning Go (book)|books|44.00"
  "MG-001|Coffee mug|home|12.00" "LM-450|Desk lamp|home|39.90" "CH-900|Ergonomic chair|furniture|449.00" "DS-140|Standing desk|furniture|599.00"
  "TS-BLK|Black t-shirt|clothing|19.99" "HD-GRY|Grey hoodie|clothing|49.00" "BP-30L|30L backpack|outdoor|79.95" "BT-750|Water bottle|outdoor|24.50")
STATUS=(delivered delivered delivered delivered shipped shipped processing pending cancelled returned)
CHANNELS=(web web web mobile mobile store phone)
PAYMENTS=(credit_card credit_card credit_card paypal apple_pay google_pay gift_card)
TAGS=(new_customer repeat_customer vip promo black_friday free_shipping express)
NOTES=("Leave at the front door" "Please gift wrap" "Call before delivery" "Fragile, handle with care" "Customer asked for a paper invoice"
  "Delivery after 5pm only" "Second attempt at delivery" "")

# pick sets R to a random element. It never runs in a $(...) subshell, because
# older bash (macOS 3.2) would then repeat the same "random" value every time.
pick() { local -a a=("$@"); RI=$(( RANDOM % ${#a[@]} )); R="${a[RI]}"; }
now_ms=$(( $(date +%s) * 1000 ))
range_ms=$(( 30 * 24 * 3600 * 1000 ))   # spread docs over the last 30 days
RANDOM=$$

doc() {
  local n="$1" city country lat lon fn ln ts items="" total_cents=0 count=0 i nitems sku pname cat price qty line
  local tags status channel payment currency gift notes fl ll
  pick "${CITIES[@]}"; IFS='|' read -r city country lat lon <<<"$R"
  pick "${FIRST[@]}"; fn="$R"; fl="${FIRST_LC[RI]}"
  pick "${LAST[@]}"; ln="$R"; ll="${LAST_LC[RI]}"
  ts=$(( now_ms - ( (RANDOM * 32768 + RANDOM) * 1000 ) % range_ms ))
  nitems=$(( RANDOM % 4 + 1 ))
  for ((i = 0; i < nitems; i++)); do
    pick "${PRODUCTS[@]}"; IFS='|' read -r sku pname cat price <<<"$R"
    qty=$(( RANDOM % 3 + 1 ))
    line=$(( ${price%.*} * 100 + 10#${price#*.} ))
    total_cents=$(( total_cents + line * qty )); count=$(( count + qty ))
    items="$items${items:+,}{\"sku\":\"$sku\",\"name\":\"$pname\",\"category\":\"$cat\",\"qty\":$qty,\"price\":$price}"
  done
  pick "${TAGS[@]}"; tags="\"$R\""
  if [ $(( RANDOM % 3 )) = 0 ]; then pick "${TAGS[@]}"; [ "\"$R\"" != "$tags" ] && tags="$tags,\"$R\""; fi
  pick "${STATUS[@]}"; status="$R"
  pick "${CHANNELS[@]}"; channel="$R"
  pick "${PAYMENTS[@]}"; payment="$R"
  pick "${NOTES[@]}"; notes="$R"
  case "$country" in CA) currency=CAD ;; US) currency=USD ;; GB) currency=GBP ;; JP) currency=JPY ;; AU) currency=AUD ;; BR) currency=BRL ;; *) currency=EUR ;; esac
  if [ $(( RANDOM % 8 )) = 0 ]; then gift=true; else gift=false; fi
  printf '{"index":{}}\n'
  printf '{"@timestamp":%s,"order_id":"ORD-%07d","status":"%s","channel":"%s","payment_method":"%s","currency":"%s","total":%d.%02d,"discount_pct":%d,"item_count":%d,"is_gift":%s,"client_ip":"%d.%d.%d.%d","tags":[%s],"notes":"%s","customer":{"id":"C%05d","name":"%s %s","email":"%s.%s@example.com","country":"%s","city":"%s","location":{"lat":%s,"lon":%s}},"items":[%s]}\n' \
    "$ts" "$n" "$status" "$channel" "$payment" "$currency" \
    $(( total_cents / 100 )) $(( total_cents % 100 )) $(( (RANDOM % 5) * 5 )) "$count" "$gift" \
    $(( RANDOM % 223 + 1 )) $(( RANDOM % 256 )) $(( RANDOM % 256 )) $(( RANDOM % 254 + 1 )) \
    "$tags" "$notes" $(( RANDOM % 5000 )) "$fn" "$ln" \
    "$fl" "$ll" "$country" "$city" "$lat" "$lon" "$items"
}

start=$(date +%s)
sent=0; errors=0
# Continue numbering after any docs already in the index, so re-runs add new order ids.
offset="$(es GET "$INDEX/_count" 2>/dev/null | sed -n 's/.*"count": *\([0-9]*\).*/\1/p')"; offset="${offset:-0}"
echo "Loading $COUNT documents into $INDEX in batches of $BATCH"
while [ "$sent" -lt "$COUNT" ]; do
  n=$(( COUNT - sent < BATCH ? COUNT - sent : BATCH ))
  : >"$TMP/bulk.ndjson"
  for ((j = 1; j <= n; j++)); do doc $(( offset + sent + j )) >>"$TMP/bulk.ndjson"; done
  resp="$(es POST "$INDEX/_bulk" "$TMP/bulk.ndjson")" || { echo "bulk request failed: ${resp:0:400}" >&2; exit 1; }
  case "$resp" in
    *'"errors":true'*) errors=$(( errors + 1 )); echo "  warning: some documents in this batch were rejected: ${resp:0:300}" >&2 ;;
  esac
  sent=$(( sent + n ))
  printf '  %d / %d\n' "$sent" "$COUNT"
done

es POST "$INDEX/_refresh" >/dev/null || true
total="$(es GET "$INDEX/_count" | sed -n 's/.*"count": *\([0-9]*\).*/\1/p')"
echo "Done in $(( $(date +%s) - start ))s. $INDEX now holds ${total:-?} documents.$( [ "$errors" -gt 0 ] && echo " $errors batch(es) had rejected documents, see warnings above.")"
echo "Try it in esadmin: Indices -> $INDEX, Mappings -> $INDEX, Search with  status:delivered AND customer.country:CA"
