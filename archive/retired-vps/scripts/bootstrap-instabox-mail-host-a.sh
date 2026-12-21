#!/usr/bin/env bash
set -Eeuo pipefail

# Bootstrap only the forward A record required before a provider can assign
# custom reverse DNS. The IP must be provider-confirmed static and dedicated,
# confirmed by InstaBox/AWS and supplied as a protected GitHub Actions variable.
: "${CLOUDFLARE_API_TOKEN:?CLOUDFLARE_API_TOKEN is required}"
: "${TESTAGRAM_MAIL_STATIC_EGRESS_IPV4:?Set the provider-confirmed TESTAGRAM_MAIL_STATIC_EGRESS_IPV4 Actions variable first}"

python3 - "$TESTAGRAM_MAIL_STATIC_EGRESS_IPV4" <<'PY'
import ipaddress, sys
try:
    address = ipaddress.ip_address(sys.argv[1].strip())
except ValueError as exc:
    raise SystemExit(f"Invalid TESTAGRAM_MAIL_STATIC_EGRESS_IPV4: {exc}")
if address.version != 4 or not address.is_global:
    raise SystemExit("TESTAGRAM_MAIL_STATIC_EGRESS_IPV4 must be a globally routable IPv4 address.")
PY

API="https://api.cloudflare.com/client/v4"
DOMAIN="testagram.site"
HOST="mail.testagram.site"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
umask 077
printf 'header = "Authorization: Bearer %s"\n' "$CLOUDFLARE_API_TOKEN" > "$TMP/curlrc"
chmod 600 "$TMP/curlrc"

status="$(curl --silent --show-error --connect-timeout 10 --max-time 30 -o "$TMP/zones.json" -w '%{http_code}' --config "$TMP/curlrc" "$API/zones?name=$DOMAIN&status=active&per_page=50")"
[[ "$status" == 200 ]] && jq -e '.success == true' "$TMP/zones.json" >/dev/null || { echo "Cloudflare zone lookup failed (HTTP $status)." >&2; exit 1; }
count="$(jq --arg domain "$DOMAIN" '[.result[]? | select(.name == $domain)] | length' "$TMP/zones.json")"
[[ "$count" == 1 ]] || { echo "Expected exactly one active Cloudflare zone for $DOMAIN; found $count." >&2; exit 1; }
zone="$(jq -r --arg domain "$DOMAIN" '.result[] | select(.name == $domain) | .id' "$TMP/zones.json")"

status="$(curl --silent --show-error --connect-timeout 10 --max-time 30 -o "$TMP/a.json" -w '%{http_code}' --config "$TMP/curlrc" "$API/zones/$zone/dns_records?type=A&name=$HOST&per_page=100")"
[[ "$status" == 200 ]] && jq -e '.success == true' "$TMP/a.json" >/dev/null || { echo "Cloudflare A-record lookup failed (HTTP $status)." >&2; exit 1; }
records="$(jq '.result | length' "$TMP/a.json")"
[[ "$records" -le 1 ]] || { echo "Multiple A records exist for $HOST; refusing ambiguous mail identity." >&2; exit 1; }

status="$(curl --silent --show-error --connect-timeout 10 --max-time 30 -o "$TMP/cname.json" -w '%{http_code}' --config "$TMP/curlrc" "$API/zones/$zone/dns_records?type=CNAME&name=$HOST&per_page=100")"
[[ "$status" == 200 ]] && jq -e '.success == true and (.result | length == 0)' "$TMP/cname.json" >/dev/null || { echo "A CNAME exists at $HOST or its lookup failed; refusing to overwrite it." >&2; exit 1; }

body="$(jq -nc --arg name "$HOST" --arg content "$TESTAGRAM_MAIL_STATIC_EGRESS_IPV4" '{type:"A",name:$name,content:$content,ttl:1,proxied:false}')"
if [[ "$records" == 1 ]]; then
  id="$(jq -r '.result[0].id' "$TMP/a.json")"
  method=PUT
  url="$API/zones/$zone/dns_records/$id"
else
  method=POST
  url="$API/zones/$zone/dns_records"
fi
status="$(curl --silent --show-error --connect-timeout 10 --max-time 30 -o "$TMP/write.json" -w '%{http_code}' -X "$method" --config "$TMP/curlrc" -H 'Content-Type: application/json' --data "$body" "$url")"
[[ "$status" == 200 || "$status" == 201 ]] && jq -e '.success == true' "$TMP/write.json" >/dev/null || { echo "Cloudflare mail A-record write failed (HTTP $status)." >&2; jq -c '{errors:[.errors[]? | {code,message}]}' "$TMP/write.json" >&2 || true; exit 1; }

# Verify public visibility through two independent recursive DNS services.
for resolver in cloudflare google; do
  visible=false
  for attempt in $(seq 1 12); do
    if [[ "$resolver" == cloudflare ]]; then
      curl --silent --show-error --connect-timeout 5 --max-time 10 --get -H 'accept: application/dns-json' --data-urlencode "name=$HOST" --data 'type=A' https://cloudflare-dns.com/dns-query > "$TMP/$resolver.json" || true
      if jq -e --arg ip "$TESTAGRAM_MAIL_STATIC_EGRESS_IPV4" '.Status == 0 and any(.Answer[]?; .type == 1 and .data == $ip)' "$TMP/$resolver.json" >/dev/null 2>&1; then visible=true; break; fi
    else
      curl --silent --show-error --connect-timeout 5 --max-time 10 --get --data-urlencode "name=$HOST" --data 'type=A' https://dns.google/resolve > "$TMP/$resolver.json" || true
      if jq -e --arg ip "$TESTAGRAM_MAIL_STATIC_EGRESS_IPV4" '.Status == 0 and any(.Answer[]?; .type == 1 and .data == $ip)' "$TMP/$resolver.json" >/dev/null 2>&1; then visible=true; break; fi
    fi
    sleep 5
  done
  [[ "$visible" == true ]] || { echo "$HOST A=$TESTAGRAM_MAIL_STATIC_EGRESS_IPV4 is not visible through the $resolver public recursive resolver." >&2; exit 1; }
done

echo "Verified public DNS: $HOST A=$TESTAGRAM_MAIL_STATIC_EGRESS_IPV4 (DNS-only)."
echo "The address was operator/provider-attested as static and dedicated; this script does not infer allocation ownership."
