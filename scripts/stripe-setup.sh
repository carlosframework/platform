#!/usr/bin/env bash
# shellcheck disable=SC2016 # the single-quoted $names are jq's, not the shell's
#
# stripe-setup.sh: one-time setup of the Stripe objects console billing
# needs (plans 6c), in a Stripe sandbox (the default) or in live mode.
#
# It makes, if they are missing:
#   - one product per paid plan and per pack in the price book, with
#     metadata[carlos_product] = <plan> or pack/<pack>;
#   - one yearly price per product and currency, with lookup_key and
#     metadata[price_key] both set to the console's price key;
#   - the locked customer portal configuration, metadata[carlos_portal]=locked;
#   - the house coupon, metadata[carlos_coupon]=house;
#   - the webhook endpoint at $CONSOLE_URL/billing/webhook.
# Then it prints the console's non-secret environment variables.
#
# Usage:
#   CONSOLE_URL=https://console.example.com scripts/stripe-setup.sh
#       Dry run. Sends nothing to Stripe: prints every command, in order.
#   CONSOLE_URL=... scripts/stripe-setup.sh --check
#       Read only. Checks the account and its mode, finds what exists,
#       checks it the way the console's readiness check does, and prints
#       what --apply would create.
#   CONSOLE_URL=... scripts/stripe-setup.sh --apply
#       As --check, then creates whatever is missing. If it makes the
#       webhook endpoint, it writes the endpoint's signing secret to a file
#       of its own, mode 0600 in a new 0700 directory, and prints only the
#       file's path.
#   Add --live to any of the three for the live account. Live needs
#   STRIPE_LIVE_ACCOUNT=acct_... naming the live account, and an approved
#   price book. Start with a live dry run, then a live --check.
#
# Inputs (environment):
#   CONSOLE_URL          required. https://host[:port], no path.
#   STRIPE_TAX_CODE      product tax code. Default txcd_10103000 (SaaS,
#                        personal use; the accountant confirms it for live).
#   STRIPE_ACCOUNT       the sandbox the CLI must be using, without --live.
#                        Default acct_1UVFkoIiAD0xflDQ (the Carloku Sandbox).
#   STRIPE_LIVE_ACCOUNT  with --live, required: the live account the CLI must
#                        be using. It is the second confirmation of a live run.
#                        Without --live it must be unset.
#   PRICE_BOOK           the book file. Default
#                        deploy/billing/pricebook-2026-11-14-v2.json.
#   PRICE_BOOK_PATH      where the console box keeps the book, for the
#                        printed CARLOS_PRICE_BOOK. Default
#                        /etc/carlos/<book file name>.
#   PLAN_CATALOG_PATH    the console box's catalog, for the printed
#                        CARLOS_PLAN_CATALOG. Default /etc/carlos/plans.json.
#   PORTAL_RETURN_URL    the portal's default return URL. Default
#                        $CONSOLE_URL/.
#   PORTAL_HEADLINE      optional portal headline, up to 60 characters.
#   PORTAL_CUSTOMER_UPDATES  what a customer may edit in the portal, some of
#                        "address name tax_id". Default all three.
#   PORTAL_PRIVACY_URL   optional https privacy policy URL for the portal.
#   PORTAL_TERMS_URL     optional https terms of service URL for the portal.
#   HOUSE_COUPON_NAME    coupon name, up to 40 characters. Default House.
#   PRODUCT_NAME_<NAME>  optional product name override, e.g.
#                        PRODUCT_NAME_PERSONAL or PRODUCT_NAME_PACK_APPS.
#   STRIPE_PROJECT_NAME  optional stripe CLI project (--project-name).
#   STRIPE_API_KEY       optional; overrides the CLI's login. Without --live
#                        it may not be a live key, with --live it must be one.
#
# Rules this script keeps:
#   - One mode per run, never mixed. Without --live it never passes --live,
#     and the account must be STRIPE_ACCOUNT in test mode. With --live it
#     passes --live on every call, and the account must be
#     STRIPE_LIVE_ACCOUNT in live mode; the sandbox's id is refused.
#     Either way, the balance it reads, every object it lists and every
#     object it makes must carry the run's livemode, or it stops.
#   - A live run, dry runs included, refuses a price book that is not
#     approved, as a live console does.
#   - It never deletes, archives or edits an object. An object that exists
#     but is wrong stops the run, naming what is wrong, for a person to fix.
#     Lookups see only live objects: active products, prices and portal
#     configurations, valid coupons, enabled endpoints. So once a wrong
#     object is archived in the Dashboard, the next run makes a new one.
#   - It refuses to run traced (bash -x, an inherited SHELLOPTS xtrace,
#     BASH_XTRACEFD) or with BASH_ENV set: a trace would print the keys and
#     the webhook response it handles.
#   - The webhook signing secret never goes to stdout or stderr. Before
#     any write, --apply makes a 0700 directory with mktemp -d and creates
#     the secret file in it, 0600, holding it open; the secret is written
#     through that descriptor. If no endpoint is made, both are removed.
#   - Webhook endpoints of a Connect application (application set) are
#     not this account's endpoint: they are ignored, never reused.
#   - After every create it reads the object back by id, and stops unless
#     it is active, in the run's mode and the object it asked for. Each
#     create's idempotency key names the book version, so a create Stripe
#     answers with an earlier object (one since archived) stops the run:
#     replacing an object within one book version is not supported. Write
#     a new book version, with new price keys, instead.
#
# Needs bash, jq and the stripe CLI.
set -euo pipefail

# No tracing, before anything touches a key or a Stripe response: a trace
# prints every assignment, the webhook endpoint's signing secret included.
# BASH_ENV runs arbitrary code (a DEBUG trap, say) before this line.
if [[ "$-" == *x* || ":${SHELLOPTS:-}:" == *:xtrace:* || -n "${BASH_XTRACEFD+set}" || -n "${BASH_ENV+set}" ]]; then
  set +x
  printf 'stripe-setup.sh: refusing to run traced (bash -x, SHELLOPTS xtrace or BASH_XTRACEFD) or with BASH_ENV set: a trace would print secrets\n' >&2
  exit 1
fi

readonly API_VERSION="2025-02-24.acacia"
readonly WEBHOOK_EVENTS=(
  checkout.session.completed
  customer.subscription.created
  customer.subscription.updated
  customer.subscription.deleted
  invoice.paid
  invoice.payment_failed
  charge.succeeded
  charge.captured
  charge.refunded
)
readonly WEBHOOK_PATH="/billing/webhook"

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

die() { printf 'stripe-setup.sh: %s\n' "$*" >&2; exit 1; }
warn() { printf 'stripe-setup.sh: warning: %s\n' "$*" >&2; }
usage() { sed -n '4,/^set -euo/p' "${BASH_SOURCE[0]}" | sed -e '/^set -euo/d' -e 's/^# \{0,1\}//'; }

mode="dry-run"
live=false
while [[ $# -gt 0 ]]; do
  case "$1" in
    -h | --help) usage; exit 0 ;;
    --apply) mode="apply"; shift ;;
    --check) mode="check"; shift ;;
    --live) live=true; shift ;;
    *) die "unknown argument: $1 (try --help)" ;;
  esac
done
if [[ "$live" == true ]]; then mode_word="live"; else mode_word="test"; fi

command -v jq >/dev/null || die "jq is needed"
if [[ "$mode" != "dry-run" ]]; then
  command -v stripe >/dev/null || die "the stripe CLI is needed"
fi

# ---------------------------------------------------------------------------
# Inputs

[[ -n "${CONSOLE_URL:-}" ]] || die "CONSOLE_URL is required, e.g. CONSOLE_URL=https://console.example.com"
console_url="${CONSOLE_URL%/}"
[[ "$console_url" =~ ^https://[A-Za-z0-9.-]+(:[0-9]+)?$ ]] ||
  die "CONSOLE_URL must be https://host or https://host:port, with no path"
webhook_url="$console_url$WEBHOOK_PATH"

tax_code="${STRIPE_TAX_CODE:-txcd_10103000}"
[[ "$tax_code" =~ ^txcd_[0-9]{8}$ ]] || die "STRIPE_TAX_CODE must look like txcd_ and eight digits"

readonly SANDBOX_ACCOUNT="acct_1UVFkoIiAD0xflDQ" # the Carloku Sandbox
if [[ "$live" == true ]]; then
  # The second confirmation: a live run names the live account itself, and
  # Stripe has to report that same account (preflight).
  account="${STRIPE_LIVE_ACCOUNT:-}"
  [[ -n "$account" ]] || die "--live needs STRIPE_LIVE_ACCOUNT=acct_..., the live account's id, as a second confirmation"
  [[ "$account" =~ ^acct_[A-Za-z0-9]+$ ]] || die "STRIPE_LIVE_ACCOUNT must look like acct_..."
  [[ "$account" != "$SANDBOX_ACCOUNT" ]] || die "STRIPE_LIVE_ACCOUNT is the Carloku Sandbox, not a live account"
  [[ -z "${STRIPE_ACCOUNT:-}" || "${STRIPE_ACCOUNT}" == "$account" ]] ||
    die "STRIPE_ACCOUNT names another account than STRIPE_LIVE_ACCOUNT. Unset STRIPE_ACCOUNT for a live run"
else
  [[ -z "${STRIPE_LIVE_ACCOUNT:-}" ]] || die "STRIPE_LIVE_ACCOUNT is set but --live is not. Pass --live for a live run, or unset it"
  account="${STRIPE_ACCOUNT:-$SANDBOX_ACCOUNT}"
  [[ "$account" =~ ^acct_[A-Za-z0-9]+$ ]] || die "STRIPE_ACCOUNT must look like acct_..."
fi

book_file="${PRICE_BOOK:-$here/../deploy/billing/pricebook-2026-11-14-v2.json}"
[[ -r "$book_file" ]] || die "PRICE_BOOK $book_file cannot be read"
book_path="${PRICE_BOOK_PATH:-/etc/carlos/$(basename "$book_file")}"
catalog_path="${PLAN_CATALOG_PATH:-/etc/carlos/plans.json}"

return_url="${PORTAL_RETURN_URL:-$console_url/}"
headline="${PORTAL_HEADLINE:-}"
privacy_url="${PORTAL_PRIVACY_URL:-}"
terms_url="${PORTAL_TERMS_URL:-}"
coupon_name="${HOUSE_COUPON_NAME-House}"
read -r -a customer_updates <<<"${PORTAL_CUSTOMER_UPDATES:-address name tax_id}"
((${#customer_updates[@]} > 0)) || die "PORTAL_CUSTOMER_UPDATES is empty"
for u in "${customer_updates[@]}"; do
  case "$u" in address | name | tax_id) ;; *) die "PORTAL_CUSTOMER_UPDATES may hold only address, name and tax_id, not $u" ;; esac
done
project="${STRIPE_PROJECT_NAME:-}"

check_url() { [[ -z "$2" || "$2" =~ ^https://[A-Za-z0-9.-]+(:[0-9]+)?(/[A-Za-z0-9._~/%?=\&-]*)?$ ]] || die "$1 must be an https URL"; }
check_text() { [[ "$2" != *[[:cntrl:]]* ]] || die "$1 has a control character"; ((${#2} <= $3)) || die "$1 is longer than $3 characters"; }
check_url PORTAL_RETURN_URL "$return_url"
check_url PORTAL_PRIVACY_URL "$privacy_url"
check_url PORTAL_TERMS_URL "$terms_url"
check_text PORTAL_HEADLINE "$headline" 60
check_text HOUSE_COUPON_NAME "$coupon_name" 40
[[ -z "$project" || "$project" =~ ^[A-Za-z0-9_-]+$ ]] || die "STRIPE_PROJECT_NAME must be letters, digits, - and _"

# A key in the environment overrides the CLI's login. It must be in the
# run's mode: never a live key without --live, only a live key with it.
if [[ -n "${STRIPE_API_KEY:-}" ]]; then
  if [[ "$live" == true ]]; then
    [[ "$STRIPE_API_KEY" == sk_live_* || "$STRIPE_API_KEY" == rk_live_* ]] ||
      die "STRIPE_API_KEY is not a live key. Unset it to use the CLI's live login, or set a live key"
  else
    [[ "$STRIPE_API_KEY" != *_live_* ]] || die "STRIPE_API_KEY holds a live key but --live is not set"
  fi
fi

# ---------------------------------------------------------------------------
# The price book: the one source of names, currencies and amounts.

jq -e '
  (.version | type == "string" and test("^[A-Za-z0-9._-]+$"))
  and (.status == "draft" or .status == "approved")
  and (.currencies | type == "array" and length > 0 and all(. == "usd" or . == "eur" or . == "gbp"))
  and (.plans | type == "object") and (.packs | type == "object")
  and ([.plans[], .packs[]] | all(type == "object" and all(.[]; type == "number" and . > 0 and . == floor)))
' "$book_file" >/dev/null || die "$book_file is not a price book this script understands"

book_version="$(jq -r .version "$book_file")"
book_status="$(jq -r .status "$book_file")"
# A live console refuses a draft book (cmd/console/billing.go), so a live
# run makes nothing from one.
[[ "$live" != true || "$book_status" == approved ]] ||
  die "$book_file is $book_status. A live run needs an approved price book"
read -r -a currencies <<<"$(jq -r '.currencies | join(" ")' "$book_file")"
read -r -a plan_names <<<"$(jq -r '.plans | keys_unsorted | join(" ")' "$book_file")"
read -r -a pack_names <<<"$(jq -r '.packs | keys_unsorted | join(" ")' "$book_file")"
for c in "${currencies[@]}"; do
  jq -e --arg c "$c" '[.plans[], .packs[]] | all(has($c))' "$book_file" >/dev/null ||
    die "$book_file does not price everything in $c"
done
[[ " ${plan_names[*]} " != *" pack "* ]] || die "a paid plan may not be named pack"

# ---------------------------------------------------------------------------
# Printing and running commands

readonly SQ="'\\''"
quote() {
  if [[ "$1" =~ ^[A-Za-z0-9_@%+=:,./-]+$ ]]; then
    printf '%s' "$1"
  else
    printf "'%s'" "${1//\'/$SQ}"
  fi
}
show() {
  local first=1 w
  for w in "$@"; do
    if ((first)); then printf '%s' "$w"; first=0
    elif [[ "$w" == -d ]]; then printf ' \\\n    -d'
    else printf ' %s' "$(quote "$w")"
    fi
  done
  printf '\n'
}

# stripe_cmd fills the array cmd with one stripe CLI call.
cmd=()
stripe_cmd() {
  local verb="$1" path="$2"
  shift 2
  cmd=(stripe "$verb" "$path" --stripe-version "$API_VERSION")
  [[ "$live" != true ]] || cmd+=(--live)
  [[ -z "$project" ]] || cmd+=(--project-name "$project")
  [[ "$verb" != post ]] || cmd+=(--confirm)
  cmd+=("$@")
}

# call runs cmd and leaves the response in $out. It stops on a failed call
# or a Stripe error. The response is never printed: a webhook endpoint's
# carries its signing secret.
out=""
call() {
  local rc=0
  printf '+ '; show "${cmd[@]}"
  out="$("${cmd[@]}")" || rc=$?
  if jq -e 'type == "object" and has("error")' >/dev/null 2>&1 <<<"$out"; then
    die "Stripe refused the call above: $(jq -r '.error | [.type, .code, .message] | map(select(. != null)) | join(": ")' <<<"$out")"
  fi
  ((rc == 0)) || die "the call above failed (exit $rc)"
  jq -e 'type == "object"' >/dev/null 2>&1 <<<"$out" || die "the call above did not answer with a JSON object"
}

# read_call is a read: printed in a dry run, run otherwise.
read_call() {
  stripe_cmd "$@"
  if [[ "$mode" == "dry-run" ]]; then show "${cmd[@]}"; return 0; fi
  call
}

# write_call is a create: printed in a dry run and in --check, run in --apply.
# It returns 1 when it did not run.
write_call() {
  stripe_cmd "$@"
  if [[ "$mode" != "apply" ]]; then show "${cmd[@]}"; return 1; fi
  call
}

# list_all reads every page of a list into $out as one JSON array.
list_all() {
  local path="$1"
  shift
  local all="[]" after=""
  while :; do
    if [[ -n "$after" ]]; then
      read_call get "$path" -d limit=100 -d "starting_after=$after" "$@"
    else
      read_call get "$path" -d limit=100 "$@"
    fi
    if [[ "$mode" == "dry-run" ]]; then out="[]"; return 0; fi
    jq -e '.object == "list" and (.data | type == "array")' >/dev/null <<<"$out" || die "$path did not answer with a list"
    jq -e --argjson live "$live" '.data | all(.livemode == $live)' >/dev/null <<<"$out" ||
      die "$path returned an object that is not in $mode_word mode. Stopping"
    all="$(jq -c --argjson a "$all" '$a + .data' <<<"$out")"
    jq -e '.has_more == true and (.data | length) > 0' >/dev/null <<<"$out" || break
    after="$(jq -r '.data[-1].id' <<<"$out")"
  done
  out="$all"
}

# made_object checks a created object is in the run's mode and sets $id.
id=""
made_object() {
  jq -e --arg p "$1" --argjson live "$live" '.livemode == $live and (.id | type == "string" and startswith($p))' >/dev/null <<<"$out" ||
    die "the object just made is not a $mode_word-mode $1 object"
  id="$(jq -r .id <<<"$out")"
}

# read_back reads the object just made, $id, again by id into $out, and
# stops unless <problem> (a jq program over it, with the given jq args)
# comes back empty. A create Stripe answers by replaying an earlier response
# under the same idempotency key carries that object's old state; only a
# fresh read shows whether it has since been archived or changed.
read_back() { # <what> <path> <problem> [jq args...] -- [read args...]
  local what="$1" path="$2" prog="$3" problem
  shift 3
  local jqargs=()
  while [[ $# -gt 0 && "$1" != -- ]]; do jqargs+=("$1"); shift; done
  [[ $# -gt 0 ]] && shift
  read_call get "$path/$id" "$@"
  jq -e --arg id "$id" '.id == $id' >/dev/null <<<"$out" || die "reading $what $id back returned another object. Stopping"
  problem="$(jq -r "${jqargs[@]}" "$prog" <<<"$out")"
  [[ -z "$problem" ]] ||
    die "the create for $what was answered with $id, which is $problem. Stripe replayed an earlier create under the same idempotency key, for an object since archived or changed. Replacing an object within one book version is not supported: write a new price book version (new file, new version, new price keys) and run with it"
}

ids='{}'    # what the env block prints
prices='{}' # price key -> price id
remember() { ids="$(jq -c --arg k "$1" --arg v "$2" '. + {($k): $v}' <<<"$ids")"; }

placeholder() { printf '<%s>' "$1"; }

# ---------------------------------------------------------------------------
# The console's readiness rules (internal/billingstripe/adapter.go), as jq.

readonly PRICE_PROBLEM='
  def own_options:
    .currency as $c | .unit_amount as $a | .tax_behavior as $t
    | (.currency_options // {}) as $o
    | ($o | length) == 0
      or (($o | length) == 1 and ($o | has($c))
          and $o[$c].unit_amount == $a
          and (($o[$c].tax_behavior // "") == "" or $o[$c].tax_behavior == $t));
  if .active != true then "not active"
  elif .livemode != '"$live"' then "not in '"$mode_word"' mode"
  elif .product != $product then "on another product"
  elif .currency != $currency then "in another currency"
  elif .unit_amount != $amount then "its amount is not the one in the book"
  elif (.recurring | type) != "object" then "not recurring"
  elif .recurring.interval != "year" or .recurring.interval_count != 1 then "not billed once a year"
  elif .recurring.usage_type != "licensed" then "not licensed"
  elif .billing_scheme != "per_unit" then "not per unit"
  elif .tax_behavior != "exclusive" then "not tax exclusive"
  elif .transform_quantity != null then "has a quantity transform"
  elif (own_options | not) then "has another currency option"
  elif (.metadata.price_key // "") != $key then "its metadata price_key is not its key"
  else "" end'

readonly PRODUCT_PROBLEM='
  if .active != true then "not active"
  elif .livemode != '"$live"' then "not in '"$mode_word"' mode"
  elif (.metadata.carlos_product // "") != $meta then "not the product for \($meta)"
  else "" end'

readonly PORTAL_PROBLEM='
  .features as $f
  | if .active != true then "not active"
  elif .livemode != '"$live"' then "not in '"$mode_word"' mode"
  elif $f.payment_method_update.enabled != true then "payment method updates are off"
  elif $f.invoice_history.enabled != true then "invoice history is off"
  elif $f.subscription_update.enabled == true then "subscription updates are on"
  elif $f.subscription_cancel.enabled == true then "cancellation is on"
  elif ($f.subscription_pause.enabled // false) == true then "pause is on"
  elif $f.customer_update.enabled == true
       and ([$f.customer_update.allowed_updates[]? | select(. != "address" and . != "name" and . != "tax_id")] | length) > 0
    then "customers may edit more than address, name and tax id"
  else "" end'

readonly COUPON_PROBLEM='
  if .valid != true then "not valid"
  elif .livemode != '"$live"' then "not in '"$mode_word"' mode"
  elif .percent_off != 100 then "not 100% off"
  elif .amount_off != null then "has an amount off"
  elif .duration != "forever" then "not forever"
  elif ((.applies_to.products // []) | length) > 0 then "limited to some products"
  elif .max_redemptions != null then "has a redemption limit"
  elif .redeem_by != null then "has a redemption deadline"
  else "" end'

readonly WEBHOOK_PROBLEM='
  if .application != null then "the endpoint of a Connect application"
  elif .livemode != '"$live"' then "not in '"$mode_word"' mode"
  elif .status != "enabled" then "not enabled"
  elif .api_version != $version then "its API version is not \($version)"
  elif (.enabled_events | sort) != ($events | sort) then "its events are not the nine the console reads"
  else "" end'

# ---------------------------------------------------------------------------
# 0. Preflight: the expected account, in the run's mode, nothing else.

# The webhook signing secret's file, made before any write: a new 0700
# directory from mktemp -d, so nobody else can place anything in it, and in
# it a new file, 0600, created exclusively and held open on descriptor 9.
# The secret is written through the descriptor, never by reopening the
# path. Unless a secret was written, both are removed on exit, by exact
# path.
secret_dir=""
secret_file=""
secret_written=0
cleanup_secret() {
  if [[ -n "$secret_dir" && "$secret_written" == 0 ]]; then
    rm -f -- "$secret_file"
    rmdir -- "$secret_dir" 2>/dev/null || true
  fi
}
if [[ "$mode" == apply ]]; then
  secret_dir="$(mktemp -d)" || die "mktemp -d failed"
  trap cleanup_secret EXIT
  secret_file="$secret_dir/webhook-secret"
  old_umask="$(umask)"
  umask 077
  set -C
  exec 9>"$secret_file" || die "could not create $secret_file"
  set +C
  umask "$old_umask"
  [[ -f "$secret_file" && ! -L "$secret_file" ]] || die "$secret_file is not a new regular file"
fi

case "$mode" in
  dry-run) echo "# stripe-setup.sh dry run: nothing below has been sent to Stripe." ;;
  check) echo "# stripe-setup.sh --check: reads only." ;;
  apply) echo "# stripe-setup.sh --apply: creates what is missing." ;;
esac
if [[ "$live" == true ]]; then echo "# LIVE MODE, account $account."; fi
echo "# Book $book_version ($book_status): ${#plan_names[@]} plans, ${#pack_names[@]} packs, ${#currencies[@]} currencies."
echo "# $(( ${#plan_names[@]} + ${#pack_names[@]} )) products, $(( (${#plan_names[@]} + ${#pack_names[@]}) * ${#currencies[@]} )) prices, API version $API_VERSION."
echo
echo "## Preflight: the CLI must be on $account in $mode_word mode"
read_call get /v1/account
if [[ "$mode" != "dry-run" ]]; then
  got="$(jq -r '.id // ""' <<<"$out")"
  [[ "$got" == "$account" ]] || die "the stripe CLI is on account ${got:-unknown}, not $account. Stopping"
fi
# The balance says which mode the key is in, even on an account with no
# objects yet.
read_call get /v1/balance
if [[ "$mode" != "dry-run" ]]; then
  jq -e --argjson live "$live" '.object == "balance" and .livemode == $live' >/dev/null <<<"$out" ||
    die "the balance is not in $mode_word mode, so the CLI is not either. Stopping"
fi
read_call get /v1/products -d limit=1
if [[ "$mode" != "dry-run" ]]; then
  jq -e --argjson live "$live" '.object == "list" and (.data | all(.livemode == $live))' >/dev/null <<<"$out" ||
    die "the product list is not a $mode_word-mode list. Stopping"
fi
remember CARLOS_STRIPE_ACCOUNT "$account"
echo

# ---------------------------------------------------------------------------
# 1. Products, 2. prices

capitalise() { printf '%s%s' "$(printf '%s' "${1:0:1}" | tr '[:lower:]' '[:upper:]')" "${1:1}"; }

# product_name sets $pname: PRODUCT_NAME_<NAME> if set, else "Personal" for
# personal and "Apps pack" for pack/apps.
pname=""
product_name() { # <product metadata value>
  local var
  var="PRODUCT_NAME_$(printf '%s' "$1" | tr '[:lower:]/-' '[:upper:]__')"
  pname="${!var:-}"
  if [[ -z "$pname" ]]; then
    case "$1" in
      pack/*) pname="$(capitalise "${1#pack/}") pack" ;;
      *) pname="$(capitalise "$1")" ;;
    esac
  fi
  [[ -n "$pname" ]] || die "$var is empty"
  check_text "$var" "$pname" 250
}

echo "## Products: metadata[carlos_product] names each one"
list_all /v1/products
all_products="$out"
echo

setup_product() { # <metadata value> <book section> <book name>
  local meta="$1" section="$2" name="$3" found n pid made=0
  echo "## Product $meta"
  found="$(jq -c --arg m "$meta" '[.[] | select(.metadata.carlos_product == $m and .active == true)]' <<<"$all_products")"
  n="$(jq length <<<"$found")"
  if ((n > 1)); then die "$n active products have metadata[carlos_product]=$meta. Keep one, archive the others in the Dashboard, and run again"; fi
  if ((n == 1)); then
    pid="$(jq -r '.[0].id' <<<"$found")"
    local tc
    tc="$(jq -r '.[0].tax_code // "none"' <<<"$found")"
    [[ "$tc" == "$tax_code" ]] || warn "product $meta ($pid) has tax code $tc, not $tax_code. This script does not change it"
    echo "# exists: $pid"
  else
    echo "# none yet; this creates it:"
    product_name "$meta"
    if write_call post /v1/products -i "stripe-setup:$book_version:product:$meta" \
      -d "name=$pname" -d "tax_code=$tax_code" -d "metadata[carlos_product]=$meta"; then
      made_object prod_
      read_back "product $meta" /v1/products "$PRODUCT_PROBLEM" --arg meta "$meta"
      pid="$id"
      made=1
      echo "# created: $pid"
    else
      pid="$(placeholder "product $meta")"
    fi
  fi

  local existing="[]"
  if [[ "$mode" != "dry-run" && "$pid" == prod_* && "$made" == 0 ]]; then
    list_all /v1/prices -d "product=$pid" -d "expand[]=data.currency_options"
    existing="$out"
  elif [[ "$mode" == "dry-run" ]]; then
    list_all /v1/prices -d "product=$pid" -d "expand[]=data.currency_options"
  fi

  local cur key amount m problem prid
  for cur in "${currencies[@]}"; do
    if [[ "$section" == plans ]]; then key="$book_version/$name/$cur"; else key="$book_version/pack/$name/$cur"; fi
    amount="$(jq -r --arg s "$section" --arg n "$name" --arg c "$cur" '.[$s][$n][$c]' "$book_file")"
    echo "# price $key: $amount minor units a year"
    found="$(jq -c --arg k "$key" '[.[] | select((.lookup_key == $k or .metadata.price_key == $k) and .active == true)]' <<<"$existing")"
    m="$(jq length <<<"$found")"
    if ((m > 1)); then die "$m active prices on $pid claim key $key. Archive the extra ones in the Dashboard and run again"; fi
    if ((m == 1)); then
      prid="$(jq -r '.[0].id' <<<"$found")"
      problem="$(jq -r --arg key "$key" --arg currency "$cur" --argjson amount "$amount" --arg product "$pid" ".[0] | $PRICE_PROBLEM" <<<"$found")"
      [[ -z "$problem" ]] || die "price $key ($prid): $problem. The console would refuse it. Archive it in the Dashboard and run again"
      [[ "$(jq -r '.[0].lookup_key // ""' <<<"$found")" == "$key" ]] || warn "price $key ($prid) has no lookup_key $key. The console does not read it"
      echo "# exists: $prid"
    elif write_call post /v1/prices -i "stripe-setup:$book_version:price:$key" \
      -d "product=$pid" -d "currency=$cur" -d "unit_amount=$amount" \
      -d "recurring[interval]=year" -d "recurring[interval_count]=1" -d "recurring[usage_type]=licensed" \
      -d billing_scheme=per_unit -d tax_behavior=exclusive \
      -d "lookup_key=$key" -d "metadata[price_key]=$key"; then
      made_object price_
      prid="$id"
      problem="$(jq -r --arg key "$key" --arg currency "$cur" --argjson amount "$amount" --arg product "$pid" "$PRICE_PROBLEM" <<<"$out")"
      [[ -z "$problem" ]] || die "the price just made for $key ($prid): $problem. Stopping"
      read_back "price $key" /v1/prices \
        "($PRICE_PROBLEM) as \$p | if \$p == \"\" and (.lookup_key // \"\") != \$key then \"without lookup key \\(\$key)\" else \$p end" \
        --arg key "$key" --arg currency "$cur" --argjson amount "$amount" --arg product "$pid" \
        -- -d "expand[]=currency_options"
      echo "# created: $prid"
    else
      prid="$(placeholder "price $key")"
    fi
    prices="$(jq -c --arg k "$key" --arg v "$prid" '. + {($k): $v}' <<<"$prices")"
  done
  echo
}

for p in "${plan_names[@]}"; do setup_product "$p" plans "$p"; done
for p in "${pack_names[@]}"; do setup_product "pack/$p" packs "$p"; done

# ---------------------------------------------------------------------------
# 3. The locked portal configuration

echo "## The locked portal configuration: metadata[carlos_portal]=locked"
list_all /v1/billing_portal/configurations
found="$(jq -c '[.[] | select(.metadata.carlos_portal == "locked" and .active == true)]' <<<"$out")"
n="$(jq length <<<"$found")"
if ((n > 1)); then die "$n active portal configurations have metadata[carlos_portal]=locked. Deactivate the extra ones in the Dashboard and run again"; fi
if ((n == 1)); then
  portal="$(jq -r '.[0].id' <<<"$found")"
  problem="$(jq -r ".[0] | $PORTAL_PROBLEM" <<<"$found")"
  [[ -z "$problem" ]] || die "portal configuration $portal: $problem. The console would refuse it. Fix it in the Dashboard, or deactivate it, and run again"
  echo "# exists: $portal"
else
  echo "# none yet; this creates it:"
  args=(
    -d "features[payment_method_update][enabled]=true"
    -d "features[invoice_history][enabled]=true"
    -d "features[customer_update][enabled]=true"
    -d "features[subscription_update][enabled]=false"
    -d "features[subscription_cancel][enabled]=false"
    -d "default_return_url=$return_url"
  )
  for u in "${customer_updates[@]}"; do args+=(-d "features[customer_update][allowed_updates][]=$u"); done
  [[ -z "$headline" ]] || args+=(-d "business_profile[headline]=$headline")
  [[ -z "$privacy_url" ]] || args+=(-d "business_profile[privacy_policy_url]=$privacy_url")
  [[ -z "$terms_url" ]] || args+=(-d "business_profile[terms_of_service_url]=$terms_url")
  args+=(-d "metadata[carlos_portal]=locked")
  if write_call post /v1/billing_portal/configurations -i "stripe-setup:$book_version:portal:locked" "${args[@]}"; then
    made_object bpc_
    portal="$id"
    problem="$(jq -r "$PORTAL_PROBLEM" <<<"$out")"
    [[ -z "$problem" ]] || die "the portal configuration just made ($portal): $problem. Stopping"
    read_back "the locked portal configuration" /v1/billing_portal/configurations \
      "($PORTAL_PROBLEM) as \$p | if \$p == \"\" and .metadata.carlos_portal != \"locked\" then \"not the locked configuration\" else \$p end"
    echo "# created: $portal"
  else
    portal="$(placeholder "portal configuration")"
  fi
fi
remember CARLOS_STRIPE_PORTAL_CONFIGURATION "$portal"
echo

# ---------------------------------------------------------------------------
# 4. The house coupon

echo "## The house coupon: metadata[carlos_coupon]=house"
list_all /v1/coupons -d "expand[]=data.applies_to"
found="$(jq -c '[.[] | select(.metadata.carlos_coupon == "house" and .valid == true)]' <<<"$out")"
n="$(jq length <<<"$found")"
if ((n > 1)); then die "$n valid coupons have metadata[carlos_coupon]=house. Delete the extra ones in the Dashboard and run again"; fi
if ((n == 1)); then
  coupon="$(jq -r '.[0].id' <<<"$found")"
  problem="$(jq -r ".[0] | $COUPON_PROBLEM" <<<"$found")"
  [[ -z "$problem" ]] || die "house coupon $coupon: $problem. The console would refuse it. Coupons cannot be changed: delete it in the Dashboard, then run again"
  echo "# exists: $coupon"
else
  echo "# none yet; this creates it (no promotion code):"
  args=(-d percent_off=100 -d duration=forever -d "expand[]=applies_to" -d "metadata[carlos_coupon]=house")
  [[ -z "$coupon_name" ]] || args+=(-d "name=$coupon_name")
  if write_call post /v1/coupons -i "stripe-setup:$book_version:coupon:house" "${args[@]}"; then
    jq -e --argjson live "$live" '.livemode == $live and (.id | type == "string" and test("^[A-Za-z0-9_-]{1,200}$"))' >/dev/null <<<"$out" ||
      die "the coupon just made is not a $mode_word-mode coupon with a usable id"
    coupon="$(jq -r .id <<<"$out")"
    problem="$(jq -r "$COUPON_PROBLEM" <<<"$out")"
    [[ -z "$problem" ]] || die "the coupon just made ($coupon): $problem. Stopping"
    id="$coupon"
    read_back "the house coupon" /v1/coupons \
      "($COUPON_PROBLEM) as \$p | if \$p == \"\" and .metadata.carlos_coupon != \"house\" then \"not the house coupon\" else \$p end" \
      -- -d "expand[]=applies_to"
    echo "# created: $coupon"
  else
    coupon="$(placeholder "house coupon")"
  fi
fi
remember CARLOS_STRIPE_HOUSE_COUPON "$coupon"
echo

# ---------------------------------------------------------------------------
# 5. The webhook endpoint

events_json="$(printf '%s\n' "${WEBHOOK_EVENTS[@]}" | jq -R . | jq -sc .)"
echo "## The webhook endpoint: $webhook_url"
list_all /v1/webhook_endpoints
# A Connect application's endpoint at the same URL gets connected accounts'
# events, not this account's: it is not the endpoint, and is left alone.
found="$(jq -c --arg u "$webhook_url" '[.[] | select(.url == $u and .status == "enabled" and .application == null)]' <<<"$out")"
n="$(jq length <<<"$found")"
if ((n > 1)); then die "$n enabled webhook endpoints point at $webhook_url. Delete the extra ones in the Dashboard and run again"; fi
if ((n == 1)); then
  we="$(jq -r '.[0].id' <<<"$found")"
  problem="$(jq -r --arg version "$API_VERSION" --argjson events "$events_json" ".[0] | $WEBHOOK_PROBLEM" <<<"$found")"
  [[ -z "$problem" ]] || die "webhook endpoint $we: $problem. Fix its events in the Dashboard, or, for a wrong API version (fixed when an endpoint is made), disable it and run again"
  echo "# exists: $we. Its signing secret went to the file the run that made it named."
  echo "# If you do not have it, roll it in the Dashboard (Developers, Webhooks, the endpoint, Roll secret)."
else
  echo "# none yet; this creates it:"
  args=(-d "url=$webhook_url")
  for e in "${WEBHOOK_EVENTS[@]}"; do args+=(-d "enabled_events[]=$e"); done
  args+=(-d "api_version=$API_VERSION" -d "description=console billing" -d "metadata[carlos_webhook]=billing")
  if write_call post /v1/webhook_endpoints -i "stripe-setup:$book_version:webhook:$webhook_url" "${args[@]}"; then
    made_object we_
    problem="$(jq -r --arg version "$API_VERSION" --argjson events "$events_json" "$WEBHOOK_PROBLEM" <<<"$out")"
    [[ -z "$problem" ]] || die "the webhook endpoint just made ($id): $problem. Stopping"
    secret="$(jq -r '.secret // ""' <<<"$out")"
    out=""
    [[ "$secret" == whsec_* ]] || die "the new webhook endpoint ($id) came back without a signing secret. Roll its secret in the Dashboard"
    # Read back before the secret is kept: a replayed create carries the
    # secret of an endpoint that may since have been disabled.
    read_back "the webhook endpoint" /v1/webhook_endpoints \
      "($WEBHOOK_PROBLEM) as \$p | if \$p == \"\" and .url != \$url then \"at another URL\" else \$p end" \
      --arg version "$API_VERSION" --argjson events "$events_json" --arg url "$webhook_url"
    out=""
    # noclobber: the file is made new, never written through an existing one.
    if ! printf 'CARLOS_STRIPE_WEBHOOK_SECRET=%s\n' "$secret" >&9; then
      secret=""
      die "could not write $secret_file. The endpoint $id exists: roll its secret in the Dashboard (Developers, Webhooks, the endpoint, Roll secret)"
    fi
    secret=""
    exec 9>&-
    secret_written=1
    echo "# created: $id. Its signing secret is in $secret_file (mode 0600, in a new 0700 directory), and nowhere else."
    echo "# Move it into the password manager and the console's EnvironmentFile, then delete the file and its directory."
  fi
fi
echo

# ---------------------------------------------------------------------------
# The console's environment

echo "## Console environment (non-secret). Paste into the console's EnvironmentFile."
if [[ "$mode" != "apply" ]]; then
  echo "# Values in <angle brackets> are ids --apply would create."
fi
echo "CARLOS_BILLING=$mode_word"
echo "CARLOS_PLAN_CATALOG=$catalog_path"
echo "CARLOS_PRICE_BOOK=$book_path"
# Single quotes: systemd strips double quotes from an EnvironmentFile value.
echo "CARLOS_BILLING_PRICES='$(jq -cS . <<<"$prices")'"
jq -r 'to_entries[] | "\(.key)=\(.value)"' <<<"$ids"
echo
echo "## Secrets: set them by hand in the same file. Never in the repo."
echo "# CARLOS_STRIPE_SECRET_KEY      the rk_${mode_word}_ restricted key made in the Dashboard (the plans 6c runbook)"
echo "# CARLOS_STRIPE_WEBHOOK_SECRET  the whsec_ signing secret, in the file named when the endpoint is made"
